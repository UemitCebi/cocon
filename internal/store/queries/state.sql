-- Workflow state (ADR 0032).

-- name: GetWorkflowState :one
SELECT state, version, updated_at, execution_id, updated_by FROM workflow_state WHERE workflow_id = $1;

-- name: InsertWorkflowState :execrows
-- The first save; a concurrent first save wins and this one conflicts.
INSERT INTO workflow_state (workflow_id, tenant_id, state, execution_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT (workflow_id) DO NOTHING;

-- name: UpdateWorkflowState :execrows
-- Compare-and-set against the version the execution read.
UPDATE workflow_state SET state = $2, version = version + 1, updated_at = now(), execution_id = $4, updated_by = NULL
WHERE workflow_id = $1 AND version = $3;

-- name: PutWorkflowState :one
-- A person replaces the state; running executions that read the old version
-- then conflict.
INSERT INTO workflow_state (workflow_id, tenant_id, state, updated_by)
VALUES ($1, $2, $3, $4)
ON CONFLICT (workflow_id) DO UPDATE
SET state = excluded.state, version = workflow_state.version + 1, updated_at = now(), execution_id = NULL, updated_by = excluded.updated_by
RETURNING version, updated_at;

-- name: ExecutionStateWrites :many
-- Staged changes of an execution's succeeded runs, in the order they finished.
SELECT state_writes FROM node_runs
WHERE execution_id = $1 AND status = 'succeeded' AND state_writes IS NOT NULL
ORDER BY finished_at, id;

-- name: GetExecutionStateInfo :one
SELECT mode, workflow_id, tenant_id, state, state_version FROM executions WHERE id = $1;

-- name: SetExecutionStateAfter :exec
UPDATE executions SET state_after = $2 WHERE id = $1;

-- name: SeenKeys :many
-- The keys of a scope that are seen and not expired (ADR 0040).
SELECT key_hash FROM workflow_seen_keys
WHERE workflow_id = $1 AND scope = $2 AND key_hash = ANY(@hashes::bytea[]) AND expires_at > now();

-- name: InsertSeenKeys :exec
-- Saved when the execution succeeds; a key seen again keeps the later expiry.
INSERT INTO workflow_seen_keys (workflow_id, tenant_id, scope, key_hash, expires_at)
SELECT @workflow_id, @tenant_id, @scope, h, now() + make_interval(days => @ttl_days::int)
FROM unnest(@hashes::bytea[]) AS h
ON CONFLICT (workflow_id, scope, key_hash) DO UPDATE SET expires_at = GREATEST(workflow_seen_keys.expires_at, excluded.expires_at);
