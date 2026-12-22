-- +goose Up
-- Regression flags (ADR 0045 step 4): a failed run of a published workflow
-- that does an agent task flags it in the finishing transaction. Publishing
-- another version, or a person, clears the flag; only runs created after
-- regression_since count.
ALTER TABLE workflows
    ADD COLUMN regressed_at           timestamptz NULL,
    ADD COLUMN regressed_execution_id uuid NULL, -- may be gone after retention
    ADD COLUMN regressed_failures     int NOT NULL DEFAULT 0,
    ADD COLUMN regression_since       timestamptz NULL;

-- The published workflow that is started when cocon has news about the
-- project, such as a regression.
ALTER TABLE projects ADD COLUMN notify_workflow_id uuid NULL REFERENCES workflows (id) ON DELETE SET NULL;

ALTER TABLE executions DROP CONSTRAINT executions_mode_check;
ALTER TABLE executions ADD CONSTRAINT executions_mode_check
    CHECK (mode IN ('manual', 'retry', 'webhook', 'schedule', 'subworkflow', 'error', 'test', 'approval', 'agent', 'regression'));

-- Events that cocon records on its own, without a request.
ALTER TABLE audit_events DROP CONSTRAINT audit_events_via_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_via_check CHECK (via IN ('api', 'mcp', 'approval', 'engine'));

-- Outbox like error_triggers: the scheduler starts the notification workflow.
CREATE TABLE regression_notices (
    execution_id        uuid PRIMARY KEY REFERENCES executions (id) ON DELETE CASCADE,
    tenant_id           uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    notify_workflow_id  uuid NOT NULL,
    task                text NOT NULL,
    failures            int NOT NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    handled_at          timestamptz NULL,
    notify_execution_id uuid NULL,
    failure             text NULL
);
CREATE INDEX regression_notices_pending ON regression_notices (created_at) WHERE handled_at IS NULL;
ALTER TABLE regression_notices ENABLE ROW LEVEL SECURITY;
ALTER TABLE regression_notices FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON regression_notices
    USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());

-- +goose StatementBegin
CREATE FUNCTION due_regression_notices(p_limit int)
RETURNS TABLE (tenant_id uuid, execution_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT n.tenant_id, n.execution_id FROM regression_notices n
    WHERE n.handled_at IS NULL
    ORDER BY n.created_at
    LIMIT p_limit
$$;
-- +goose StatementEnd
GRANT SELECT ON regression_notices TO cocon_queue;
CREATE POLICY cocon_queue_select ON regression_notices FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
REVOKE ALL ON FUNCTION due_regression_notices(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION due_regression_notices(int) TO cocon_app;
ALTER FUNCTION due_regression_notices(int) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION due_regression_notices(int);
DROP TABLE regression_notices;
-- The guard trigger lets only retention delete audit events.
ALTER TABLE audit_events DISABLE TRIGGER audit_events_guard;
DELETE FROM audit_events WHERE via = 'engine';
ALTER TABLE audit_events ENABLE TRIGGER audit_events_guard;
ALTER TABLE audit_events DROP CONSTRAINT audit_events_via_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_via_check CHECK (via IN ('api', 'mcp', 'approval'));
DELETE FROM executions WHERE mode = 'regression';
ALTER TABLE executions DROP CONSTRAINT executions_mode_check;
ALTER TABLE executions ADD CONSTRAINT executions_mode_check
    CHECK (mode IN ('manual', 'retry', 'webhook', 'schedule', 'subworkflow', 'error', 'test', 'approval', 'agent'));
ALTER TABLE projects DROP COLUMN notify_workflow_id;
ALTER TABLE workflows
    DROP COLUMN regressed_at, DROP COLUMN regressed_execution_id,
    DROP COLUMN regressed_failures, DROP COLUMN regression_since;
