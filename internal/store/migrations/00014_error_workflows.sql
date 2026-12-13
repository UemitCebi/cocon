-- +goose Up
-- Error workflows (ADR 0024): a failed execution whose version names
-- settings.errorWorkflow gets an outbox row in its finishing transaction;
-- the scheduler starts the error workflow from it (mode 'error').
ALTER TABLE executions DROP CONSTRAINT executions_mode_check;
ALTER TABLE executions ADD CONSTRAINT executions_mode_check
    CHECK (mode IN ('manual', 'retry', 'webhook', 'schedule', 'subworkflow', 'error'));

CREATE TABLE error_triggers (
    execution_id       uuid PRIMARY KEY REFERENCES executions (id) ON DELETE CASCADE,
    tenant_id          uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    error_workflow_id  uuid NOT NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    handled_at         timestamptz NULL,
    error_execution_id uuid NULL,
    failure            text NULL
);
CREATE INDEX error_triggers_pending ON error_triggers (created_at) WHERE handled_at IS NULL;
ALTER TABLE error_triggers ENABLE ROW LEVEL SECURITY;
ALTER TABLE error_triggers FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON error_triggers
    USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());

-- Pending error triggers across tenants, without locking: each is claimed
-- with FOR UPDATE SKIP LOCKED in a tenant transaction.
-- +goose StatementBegin
CREATE FUNCTION due_error_triggers(p_limit int)
RETURNS TABLE (tenant_id uuid, execution_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT t.tenant_id, t.execution_id FROM error_triggers t
    WHERE t.handled_at IS NULL
    ORDER BY t.created_at
    LIMIT p_limit
$$;
-- +goose StatementEnd
GRANT SELECT ON error_triggers TO cocon_queue;
REVOKE ALL ON FUNCTION due_error_triggers(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION due_error_triggers(int) TO cocon_app;
ALTER FUNCTION due_error_triggers(int) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION due_error_triggers(int);
REVOKE ALL ON error_triggers FROM cocon_queue;
DROP TABLE error_triggers;
DELETE FROM executions WHERE mode = 'error';
ALTER TABLE executions DROP CONSTRAINT executions_mode_check;
ALTER TABLE executions ADD CONSTRAINT executions_mode_check
    CHECK (mode IN ('manual', 'retry', 'webhook', 'schedule', 'subworkflow'));
