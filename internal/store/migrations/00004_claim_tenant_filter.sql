-- +goose Up
-- claim_node_runs gains an optional tenant filter: NULL claims across all
-- tenants (server workers); a tenant ID restricts a worker to that tenant
-- (`cocon run`, so a local run never executes other tenants' work).
DROP FUNCTION claim_node_runs(text, int, interval, int);
-- +goose StatementBegin
CREATE FUNCTION claim_node_runs(p_worker text, p_limit int, p_lease interval, p_default_tenant_cap int, p_tenant uuid)
RETURNS TABLE (id uuid, tenant_id uuid, execution_id uuid, node_id text, lease_token uuid)
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
    WITH cand AS (
        SELECT q.id, q.tenant_id, q.available_at
        FROM node_runs q
        WHERE q.status = 'queued' AND q.available_at <= now()
          AND (p_tenant IS NULL OR q.tenant_id = p_tenant)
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
REVOKE ALL ON FUNCTION claim_node_runs(text, int, interval, int, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION claim_node_runs(text, int, interval, int, uuid) TO cocon_app;
ALTER FUNCTION claim_node_runs(text, int, interval, int, uuid) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION claim_node_runs(text, int, interval, int, uuid);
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
REVOKE ALL ON FUNCTION claim_node_runs(text, int, interval, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION claim_node_runs(text, int, interval, int) TO cocon_app;
ALTER FUNCTION claim_node_runs(text, int, interval, int) OWNER TO cocon_queue;
