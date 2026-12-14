-- +goose Up
-- Workflow state across executions (ADR 0032).
CREATE TABLE workflow_state (
    workflow_id  uuid PRIMARY KEY REFERENCES workflows (id) ON DELETE CASCADE,
    tenant_id    uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    state        jsonb NOT NULL DEFAULT '{}',
    -- Incremented by every save; executions compare-and-set against it.
    version      bigint NOT NULL DEFAULT 1,
    updated_at   timestamptz NOT NULL DEFAULT now(),
    -- The execution that saved it, NULL when a person set it.
    execution_id uuid NULL,
    updated_by   uuid NULL
);
ALTER TABLE workflow_state ENABLE ROW LEVEL SECURITY;
ALTER TABLE workflow_state FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON workflow_state USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());

-- The snapshot an execution reads (state, state_version 0 = no state yet)
-- and the state it saved.
ALTER TABLE executions ADD COLUMN state jsonb NOT NULL DEFAULT '{}';
ALTER TABLE executions ADD COLUMN state_version bigint NOT NULL DEFAULT 0;
ALTER TABLE executions ADD COLUMN state_after jsonb NULL;
-- Changes staged by core.setState, saved when the execution succeeds.
ALTER TABLE node_runs ADD COLUMN state_writes jsonb NULL;

-- +goose Down
ALTER TABLE node_runs DROP COLUMN state_writes;
ALTER TABLE executions DROP COLUMN state_after;
ALTER TABLE executions DROP COLUMN state_version;
ALTER TABLE executions DROP COLUMN state;
DROP TABLE workflow_state;
