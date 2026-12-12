-- +goose Up
-- Per-run metrics (ENGINE.md §10): items in/out, output bytes, duration of
-- the last attempt. Shown in node run summaries.
ALTER TABLE node_runs ADD COLUMN metrics jsonb NULL;

-- queue_stats aggregates the queue across tenants for the metrics endpoint.
-- It bypasses RLS (owned by cocon_queue) and returns only counts per tenant.
-- +goose StatementBegin
CREATE FUNCTION queue_stats()
RETURNS TABLE (tenant_id uuid, ready bigint, delayed bigint, running bigint, oldest_ready_seconds double precision)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT nr.tenant_id,
           count(*) FILTER (WHERE nr.status = 'queued' AND nr.available_at <= now()),
           count(*) FILTER (WHERE nr.status = 'queued' AND nr.available_at > now()),
           count(*) FILTER (WHERE nr.status = 'running'),
           coalesce(extract(epoch FROM now() - min(nr.available_at) FILTER (WHERE nr.status = 'queued' AND nr.available_at <= now())), 0)::double precision
    FROM node_runs nr
    WHERE nr.status IN ('queued', 'running')
    GROUP BY nr.tenant_id
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION queue_stats() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION queue_stats() TO cocon_app;
ALTER FUNCTION queue_stats() OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION queue_stats();
ALTER TABLE node_runs DROP COLUMN metrics;
