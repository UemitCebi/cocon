-- +goose Up
-- Inferred JSON Schema of each stored output port (ENGINE.md §6.5),
-- written with the output; the API serves the latest one per node and port.
ALTER TABLE node_run_outputs ADD COLUMN schema jsonb NULL;

-- +goose Down
ALTER TABLE node_run_outputs DROP COLUMN schema;
