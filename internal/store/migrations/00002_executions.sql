-- +goose Up
-- Workflows, versions, executions and node runs (ENGINE.md §3, ADR 0005/0009/0014).

ALTER TABLE tenants ADD COLUMN max_running_node_runs int NULL CHECK (max_running_node_runs > 0);

CREATE TABLE workflows (
    id                   uuid PRIMARY KEY,
    tenant_id            uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id           uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name                 text NOT NULL,
    published_version_id text NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX workflows_project ON workflows (tenant_id, project_id);

-- Content-addressed and immutable. The ID is unique per workflow, not
-- globally: identical content may exist in several workflows and tenants.
CREATE TABLE workflow_versions (
    workflow_id uuid NOT NULL REFERENCES workflows (id) ON DELETE CASCADE,
    id          text NOT NULL CHECK (id ~ '^sha256:[0-9a-f]{64}$'),
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    parent_id   text NULL,
    kind        text NOT NULL CHECK (kind IN ('published', 'draft_snapshot')),
    definition  jsonb NOT NULL,
    message     text NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (workflow_id, id)
);

ALTER TABLE workflows ADD FOREIGN KEY (id, published_version_id) REFERENCES workflow_versions (workflow_id, id);

CREATE TABLE executions (
    id                  uuid PRIMARY KEY,
    tenant_id           uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    workflow_id         uuid NOT NULL,
    version_id          text NOT NULL,
    mode                text NOT NULL CHECK (mode IN ('manual', 'retry', 'webhook', 'schedule', 'subworkflow')),
    status              text NOT NULL CHECK (status IN ('running', 'succeeded', 'failed', 'cancelled')),
    retry_of            uuid NULL REFERENCES executions (id),
    vars                jsonb NOT NULL DEFAULT '{}',
    error               jsonb NULL,
    cancel_requested_at timestamptz NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    finished_at         timestamptz NULL,
    FOREIGN KEY (workflow_id, version_id) REFERENCES workflow_versions (workflow_id, id)
);
CREATE INDEX executions_workflow ON executions (tenant_id, workflow_id, created_at DESC);

-- A node run is also the unit of work in the queue (ADR 0014).
CREATE TABLE node_runs (
    id            uuid PRIMARY KEY,
    tenant_id     uuid NOT NULL,
    execution_id  uuid NOT NULL REFERENCES executions (id) ON DELETE CASCADE,
    node_id       text NOT NULL,
    scope         text NOT NULL DEFAULT '',
    iteration     int  NOT NULL DEFAULT 0,
    status        text NOT NULL CHECK (status IN ('queued', 'running', 'succeeded', 'skipped', 'failed', 'interrupted', 'cancelled')),
    idempotent    boolean NOT NULL,
    loop_done     boolean NOT NULL DEFAULT false,
    attempt       int  NOT NULL DEFAULT 1,
    crash_attempt int  NOT NULL DEFAULT 0,
    available_at  timestamptz NOT NULL DEFAULT now(),
    lease_token   uuid NULL,
    lease_until   timestamptz NULL,
    worker_id     text NULL,
    inputs        jsonb NOT NULL DEFAULT '[]',
    state         jsonb NULL,
    output_source uuid NULL REFERENCES node_runs (id),
    error         jsonb NULL,
    attempts_log  jsonb NOT NULL DEFAULT '[]',
    created_at    timestamptz NOT NULL DEFAULT clock_timestamp(),
    started_at    timestamptz NULL,
    finished_at   timestamptz NULL,
    UNIQUE (execution_id, node_id, scope)
);
CREATE INDEX node_runs_claim   ON node_runs (available_at, id) WHERE status = 'queued';
CREATE INDEX node_runs_lease   ON node_runs (lease_until) WHERE status = 'running';
CREATE INDEX node_runs_running ON node_runs (tenant_id) WHERE status = 'running';

CREATE TABLE node_run_outputs (
    node_run_id uuid NOT NULL REFERENCES node_runs (id) ON DELETE CASCADE,
    port        text NOT NULL,
    tenant_id   uuid NOT NULL,
    item_count  int  NOT NULL CHECK (item_count >= 0),
    size_bytes  int  NOT NULL CHECK (size_bytes >= 0),
    items       jsonb NULL,
    PRIMARY KEY (node_run_id, port)
);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['workflows', 'workflow_versions', 'executions', 'node_runs', 'node_run_outputs'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant())', t);
    END LOOP;
END $$;
-- +goose StatementEnd

-- Wake idle workers when runnable work appears (insert or requeue). Postgres
-- collapses identical notifications within one transaction.
-- +goose StatementBegin
CREATE FUNCTION notify_node_runs() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('cocon_node_runs', '');
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER node_runs_notify AFTER INSERT OR UPDATE OF status ON node_runs
    FOR EACH ROW WHEN (NEW.status = 'queued') EXECUTE FUNCTION notify_node_runs();

-- Cross-tenant claim with a per-tenant cap on running node runs. Candidates
-- are locked (SKIP LOCKED), ranked per tenant, and only those within the cap
-- are claimed. Owned by cocon_queue (BYPASSRLS), see below.
-- +goose StatementBegin
CREATE FUNCTION claim_node_runs(p_worker text, p_limit int, p_lease interval, p_default_tenant_cap int)
RETURNS TABLE (id uuid, tenant_id uuid, execution_id uuid, node_id text, lease_token uuid)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
    WITH cand AS (
        SELECT q.id, q.tenant_id, q.available_at
        FROM node_runs q
        WHERE q.status = 'queued' AND q.available_at <= now()
        ORDER BY q.available_at, q.id
        LIMIT p_limit * 4
        FOR UPDATE SKIP LOCKED
    ), ranked AS (
        SELECT c.id, c.available_at,
               row_number() OVER (PARTITION BY c.tenant_id ORDER BY c.available_at, c.id) AS rn,
               (SELECT count(*) FROM node_runs r WHERE r.tenant_id = c.tenant_id AND r.status = 'running') AS running,
               coalesce((SELECT t.max_running_node_runs FROM tenants t WHERE t.id = c.tenant_id), p_default_tenant_cap) AS cap
        FROM cand c
    ), chosen AS (
        SELECT r.id FROM ranked r
        WHERE r.running + r.rn <= r.cap
        ORDER BY r.available_at, r.id
        LIMIT p_limit
    )
    UPDATE node_runs nr
    SET status = 'running', lease_token = gen_random_uuid(), lease_until = now() + p_lease,
        worker_id = p_worker, started_at = coalesce(nr.started_at, clock_timestamp())
    FROM chosen WHERE nr.id = chosen.id
    RETURNING nr.id, nr.tenant_id, nr.execution_id, nr.node_id, nr.lease_token
$$;
-- +goose StatementEnd

-- Lease expiry: idempotent runs with crash attempts left are requeued, the
-- rest become 'interrupted' (ADR 0005). Returns affected runs so the caller
-- can re-plan their executions.
-- +goose StatementBegin
CREATE FUNCTION sweep_expired_node_runs(p_max_crash_attempts int)
RETURNS TABLE (id uuid, tenant_id uuid, execution_id uuid, new_status text)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
    WITH expired AS (
        SELECT q.id FROM node_runs q
        WHERE q.status = 'running' AND q.lease_until < now()
        FOR UPDATE SKIP LOCKED
    )
    UPDATE node_runs nr
    SET status = CASE WHEN nr.idempotent AND nr.crash_attempt < p_max_crash_attempts THEN 'queued' ELSE 'interrupted' END,
        crash_attempt = nr.crash_attempt + 1,
        lease_token = NULL, lease_until = NULL, worker_id = NULL, available_at = now(),
        finished_at = CASE WHEN nr.idempotent AND nr.crash_attempt < p_max_crash_attempts THEN NULL ELSE clock_timestamp() END,
        error = CASE WHEN nr.idempotent AND nr.crash_attempt < p_max_crash_attempts THEN nr.error
                ELSE jsonb_build_object('code', 'interrupted', 'message', 'worker lost while running; the node may or may not have completed') END
    FROM expired WHERE nr.id = expired.id
    RETURNING nr.id, nr.tenant_id, nr.execution_id, nr.status
$$;
-- +goose StatementEnd

GRANT SELECT, UPDATE ON node_runs TO cocon_queue;
GRANT SELECT ON tenants TO cocon_queue;
GRANT CREATE ON SCHEMA public TO cocon_queue; -- required to own functions in public
REVOKE ALL ON FUNCTION claim_node_runs(text, int, interval, int), sweep_expired_node_runs(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION claim_node_runs(text, int, interval, int), sweep_expired_node_runs(int) TO cocon_app;
ALTER FUNCTION claim_node_runs(text, int, interval, int) OWNER TO cocon_queue;
ALTER FUNCTION sweep_expired_node_runs(int) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION sweep_expired_node_runs(int);
DROP FUNCTION claim_node_runs(text, int, interval, int);
REVOKE CREATE ON SCHEMA public FROM cocon_queue;
REVOKE ALL ON tenants FROM cocon_queue;
DROP TABLE node_run_outputs;
DROP TABLE node_runs;
DROP FUNCTION notify_node_runs();
DROP TABLE executions;
ALTER TABLE workflows DROP CONSTRAINT workflows_id_published_version_id_fkey;
DROP TABLE workflow_versions;
DROP TABLE workflows;
ALTER TABLE tenants DROP COLUMN max_running_node_runs;
