-- +goose Up
-- The agent task a published workflow does (ADR 0045 step 3), taken from
-- the published definition's crystallizedFrom. One workflow per task and
-- project; the latest publish wins.
ALTER TABLE workflows ADD COLUMN task text NULL;
CREATE UNIQUE INDEX workflows_task ON workflows (project_id, task) WHERE task IS NOT NULL;

-- +goose Down
DROP INDEX workflows_task;
ALTER TABLE workflows DROP COLUMN task;
