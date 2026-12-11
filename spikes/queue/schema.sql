-- Spike schema: the subset of docs/ENGINE.md §3 needed to exercise the queue.
-- Applied as the owner (superuser in tests). The app connects as cocon_app (RLS).

GRANT USAGE ON SCHEMA public TO cocon_app;

CREATE FUNCTION app_current_tenant() RETURNS uuid
LANGUAGE sql STABLE PARALLEL SAFE AS $$
    SELECT NULLIF(current_setting('app.tenant_id', true), '')::uuid
$$;

CREATE TABLE executions (
    id          uuid PRIMARY KEY,
    tenant_id   uuid NOT NULL,
    status      text NOT NULL DEFAULT 'running',
    created_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    finished_at timestamptz
);

CREATE TABLE node_runs (
    id            uuid PRIMARY KEY,
    tenant_id     uuid NOT NULL,
    execution_id  uuid NOT NULL REFERENCES executions (id),
    node_id       text NOT NULL,
    scope         text NOT NULL DEFAULT '',
    status        text NOT NULL,
    attempt       int  NOT NULL DEFAULT 1,
    crash_attempt int  NOT NULL DEFAULT 0,
    available_at  timestamptz NOT NULL DEFAULT now(),
    lease_token   uuid,
    lease_until   timestamptz,
    worker_id     text,
    created_at    timestamptz NOT NULL DEFAULT clock_timestamp(),
    started_at    timestamptz,
    finished_at   timestamptz,
    UNIQUE (execution_id, node_id, scope)
);
CREATE INDEX node_runs_claim ON node_runs (available_at) WHERE status = 'queued';
CREATE INDEX node_runs_lease ON node_runs (lease_until) WHERE status = 'running';

ALTER TABLE executions ENABLE ROW LEVEL SECURITY;
ALTER TABLE executions FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON executions
    USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());
ALTER TABLE node_runs ENABLE ROW LEVEL SECURITY;
ALTER TABLE node_runs FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON node_runs
    USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());

GRANT SELECT, INSERT, UPDATE, DELETE ON executions, node_runs TO cocon_app;

-- Wake idle workers whenever runnable work appears. One NOTIFY per statement;
-- Postgres additionally collapses identical notifications within a transaction.
CREATE FUNCTION notify_jobs() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('cocon_jobs', '');
    RETURN NULL;
END $$;
CREATE TRIGGER node_runs_notify AFTER INSERT ON node_runs
    FOR EACH STATEMENT EXECUTE FUNCTION notify_jobs();

-- Cross-tenant claim. SECURITY DEFINER so it can see all tenants' queued rows.
-- NOTE: with FORCE ROW LEVEL SECURITY, the function owner must be a superuser or
-- have BYPASSRLS, otherwise the function itself is filtered by RLS.
CREATE FUNCTION claim_node_runs(p_worker text, p_limit int, p_lease interval)
RETURNS TABLE (id uuid, tenant_id uuid, execution_id uuid, node_id text, lease_token uuid)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
    WITH c AS (
        SELECT q.id FROM node_runs q
        WHERE q.status = 'queued' AND q.available_at <= now()
        ORDER BY q.available_at
        LIMIT p_limit
        FOR UPDATE SKIP LOCKED
    )
    UPDATE node_runs nr
    SET status = 'running', lease_token = gen_random_uuid(), lease_until = now() + p_lease,
        worker_id = p_worker, started_at = coalesce(nr.started_at, clock_timestamp())
    FROM c WHERE nr.id = c.id
    RETURNING nr.id, nr.tenant_id, nr.execution_id, nr.node_id, nr.lease_token
$$;

-- Sweeper: requeue node runs whose lease expired (spike: treats all nodes as idempotent).
CREATE FUNCTION requeue_expired_node_runs() RETURNS int
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
    WITH r AS (
        UPDATE node_runs
        SET status = 'queued', lease_token = NULL, lease_until = NULL, worker_id = NULL,
            crash_attempt = crash_attempt + 1, available_at = now()
        WHERE status = 'running' AND lease_until < now()
        RETURNING 1
    )
    SELECT count(*)::int FROM r
$$;

REVOKE ALL ON FUNCTION claim_node_runs(text, int, interval), requeue_expired_node_runs() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION claim_node_runs(text, int, interval), requeue_expired_node_runs() TO cocon_app;
