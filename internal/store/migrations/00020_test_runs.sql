-- +goose Up
-- Test runs (ADR 0028) execute in hidden scratch workflows, one per project
-- and workflow key, never listed, exported, deployed or activated.
ALTER TABLE workflows ADD COLUMN test_of text NULL;
CREATE UNIQUE INDEX workflows_project_test_of ON workflows (project_id, test_of) WHERE test_of IS NOT NULL;
ALTER TABLE workflows ADD CONSTRAINT workflows_test_not_keyed CHECK (test_of IS NULL OR key IS NULL);

ALTER TABLE executions DROP CONSTRAINT executions_mode_check;
ALTER TABLE executions ADD CONSTRAINT executions_mode_check
    CHECK (mode IN ('manual', 'retry', 'webhook', 'schedule', 'subworkflow', 'error', 'test'));

-- +goose Down
DELETE FROM executions WHERE mode = 'test';
ALTER TABLE executions DROP CONSTRAINT executions_mode_check;
ALTER TABLE executions ADD CONSTRAINT executions_mode_check
    CHECK (mode IN ('manual', 'retry', 'webhook', 'schedule', 'subworkflow', 'error'));
DELETE FROM workflows WHERE test_of IS NOT NULL;
ALTER TABLE workflows DROP CONSTRAINT workflows_test_not_keyed;
DROP INDEX workflows_project_test_of;
ALTER TABLE workflows DROP COLUMN test_of;
