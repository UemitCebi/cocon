-- +goose Up
-- Schedule triggers (ADR 0023): one row per schedule node of an active
-- workflow, synced from the published version. spec is "cron:<expr>" or
-- "every:<duration>"; next_run_at is kept across republishing while spec
-- and timezone stay the same.
CREATE TABLE schedules (
    tenant_id         uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    workflow_id       uuid NOT NULL REFERENCES workflows (id) ON DELETE CASCADE,
    node_id           text NOT NULL,
    spec              text NOT NULL,
    timezone          text NOT NULL,
    overlap           text NOT NULL CHECK (overlap IN ('skip', 'allow')),
    next_run_at       timestamptz NOT NULL,
    last_execution_id uuid NULL,
    last_run_at       timestamptz NULL,
    PRIMARY KEY (workflow_id, node_id)
);
CREATE INDEX schedules_due ON schedules (next_run_at);
ALTER TABLE schedules ENABLE ROW LEVEL SECURITY;
ALTER TABLE schedules FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON schedules
    USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());

-- Due schedules across tenants, without locking: each one is then claimed
-- with FOR UPDATE SKIP LOCKED in a tenant transaction that also starts the
-- execution, so several schedulers never fire a schedule twice.
-- +goose StatementBegin
CREATE FUNCTION due_schedules(p_limit int)
RETURNS TABLE (tenant_id uuid, workflow_id uuid, node_id text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT s.tenant_id, s.workflow_id, s.node_id FROM schedules s
    WHERE s.next_run_at <= now()
    ORDER BY s.next_run_at
    LIMIT p_limit
$$;
-- +goose StatementEnd
GRANT SELECT ON schedules TO cocon_queue;
REVOKE ALL ON FUNCTION due_schedules(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION due_schedules(int) TO cocon_app;
ALTER FUNCTION due_schedules(int) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION due_schedules(int);
REVOKE ALL ON schedules FROM cocon_queue;
DROP TABLE schedules;
