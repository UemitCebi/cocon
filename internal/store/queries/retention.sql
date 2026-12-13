-- name: PruneOutputs :exec
UPDATE node_run_outputs SET items = NULL, items_blob = NULL
WHERE (items IS NOT NULL OR items_blob IS NOT NULL) AND node_run_id IN (SELECT nr.id FROM node_runs nr WHERE nr.execution_id = ANY(sqlc.arg('ids')::uuid[]));

-- name: PruneRunState :exec
UPDATE node_runs SET state = NULL, resume = NULL
WHERE execution_id = ANY(sqlc.arg('ids')::uuid[]) AND (state IS NOT NULL OR resume IS NOT NULL);

-- name: DeleteResponses :exec
DELETE FROM execution_responses WHERE execution_id = ANY(sqlc.arg('ids')::uuid[]);

-- name: MarkPruned :execrows
UPDATE executions SET data_pruned_at = now()
WHERE id = ANY(sqlc.arg('ids')::uuid[]) AND data_pruned_at IS NULL AND finished_at IS NOT NULL;

-- name: DeleteExecutions :execrows
DELETE FROM executions e
WHERE e.id = ANY(sqlc.arg('ids')::uuid[]) AND e.finished_at IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM executions r WHERE r.retry_of = e.id);

-- name: SetRetention :one
UPDATE tenants SET data_retention_days = sqlc.narg('data_days'), execution_retention_days = sqlc.narg('execution_days'),
    audit_retention_days = sqlc.narg('audit_days')
WHERE id = $1
RETURNING *;
