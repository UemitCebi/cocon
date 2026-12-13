-- +goose Up
-- Large outputs are stored as a blob (ADR 0024): items is NULL and
-- items_blob names the blob (referenced from blob_refs by the execution).
ALTER TABLE node_run_outputs ADD COLUMN items_blob text NULL;

-- +goose Down
ALTER TABLE node_run_outputs DROP COLUMN items_blob;
