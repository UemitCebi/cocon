-- +goose Up
-- Sub-workflows (ADR 0024). A child started by a waiting Execute
-- Sub-Workflow run points at that run (parent_run_id, in start order
-- child_index) and at its execution (parent_execution_id, for cancelling
-- children). depth counts the nesting and is capped by the engine.
ALTER TABLE executions
    ADD COLUMN parent_execution_id uuid NULL REFERENCES executions (id) ON DELETE SET NULL,
    ADD COLUMN parent_run_id       uuid NULL,
    ADD COLUMN child_index         int  NULL,
    ADD COLUMN depth               int  NOT NULL DEFAULT 0 CHECK (depth >= 0);
CREATE INDEX executions_parent_run ON executions (parent_run_id, child_index) WHERE parent_run_id IS NOT NULL;
CREATE INDEX executions_parent ON executions (parent_execution_id) WHERE parent_execution_id IS NOT NULL;

-- +goose Down
ALTER TABLE executions DROP COLUMN depth, DROP COLUMN child_index, DROP COLUMN parent_run_id, DROP COLUMN parent_execution_id;
