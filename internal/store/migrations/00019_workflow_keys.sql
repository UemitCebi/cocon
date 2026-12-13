-- +goose Up
-- Workflows deployed from files are identified by a key per project, the
-- file path below workflows/ without .json (ADR 0027).
ALTER TABLE workflows ADD COLUMN key text NULL
    CHECK (length(key) <= 200 AND key ~ '^[a-z0-9][a-z0-9-]*(/[a-z0-9][a-z0-9-]*)*$');
CREATE UNIQUE INDEX workflows_project_key ON workflows (project_id, key) WHERE key IS NOT NULL;

-- +goose Down
DROP INDEX workflows_project_key;
ALTER TABLE workflows DROP COLUMN key;
