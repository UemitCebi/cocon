-- +goose Up
-- The exact canonical bytes a version id is the SHA-256 of (ADR 0022):
-- executable content only (no workflow name, no ui layout), stored verbatim
-- so ids can be verified and the definition is loaded without jsonb
-- rewriting it. NULL for versions written before this migration; those keep
-- their ids and are loaded from definition.
ALTER TABLE workflow_versions ADD COLUMN content text NULL;

-- +goose Down
ALTER TABLE workflow_versions DROP COLUMN content;
