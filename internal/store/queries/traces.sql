-- name: InsertTrace :exec
-- A new trace of an agent task (ADR 0045), with its first call.
INSERT INTO agent_traces (id, tenant_id, project_id, task, token_id, user_id, calls)
VALUES ($1, $2, $3, $4, $5, $6, 1);

-- name: TouchTrace :one
-- Counts a further call of an open trace of the token; a trace without a
-- call for 24 hours takes none (retention closes it as abandoned).
UPDATE agent_traces SET calls = calls + 1, last_call_at = now()
WHERE id = $1 AND project_id = $2 AND token_id = $3 AND status = 'open'
  AND last_call_at >= now() - interval '24 hours'
RETURNING task;

-- name: GetTrace :one
SELECT * FROM agent_traces WHERE id = $1;

-- name: EndTrace :one
-- Closes an open trace of the token with the agent's outcome.
UPDATE agent_traces SET status = $4, note = sqlc.narg('note'), ended_at = now()
WHERE id = $1 AND project_id = $2 AND token_id = $3 AND status = 'open'
RETURNING *;

-- name: TraceExecutions :many
-- The calls of a trace in order.
SELECT id, status FROM executions WHERE trace_id = $1 ORDER BY id;

-- name: SucceededTraces :many
-- The latest succeeded traces of a task, newest first (evidence for a
-- proposal).
SELECT * FROM agent_traces
WHERE project_id = $1 AND task = $2 AND status = 'succeeded'
ORDER BY id DESC LIMIT $3;

-- name: TracesByID :many
SELECT * FROM agent_traces WHERE project_id = $1 AND id = ANY(sqlc.arg('ids')::uuid[]) ORDER BY id DESC;
