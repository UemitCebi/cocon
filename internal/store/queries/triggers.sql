-- name: SetWorkflowActive :exec
UPDATE workflows SET active = $2, updated_at = now() WHERE id = $1;

-- name: DeleteStaleWebhooks :exec
-- Removes registrations of webhook nodes the live version no longer has.
DELETE FROM webhooks WHERE workflow_id = $1 AND NOT (node_id = ANY(sqlc.arg('keep')::text[]));

-- name: UpsertWebhook :exec
-- An empty path keeps (or creates) the generated one.
INSERT INTO webhooks (tenant_id, workflow_id, node_id, method, path, generated_path, active)
VALUES ($1, $2, $3, $4, coalesce(nullif(sqlc.arg('path')::text, ''), sqlc.arg('generated_path')::text), sqlc.arg('generated_path')::text, true)
ON CONFLICT (workflow_id, node_id) DO UPDATE
SET method = excluded.method,
    path = coalesce(nullif(sqlc.arg('path')::text, ''), webhooks.generated_path),
    active = true;

-- name: DeactivateWebhooks :exec
UPDATE webhooks SET active = false WHERE workflow_id = $1;

-- name: ListWebhooks :many
SELECT node_id, method, path, active FROM webhooks WHERE workflow_id = $1 ORDER BY node_id;

-- name: InsertDelivery :execrows
INSERT INTO webhook_deliveries (tenant_id, workflow_id, node_id, key, execution_id)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (workflow_id, node_id, key) DO NOTHING;

-- name: GetDelivery :one
SELECT execution_id FROM webhook_deliveries WHERE workflow_id = $1 AND node_id = $2 AND key = $3;

-- name: InsertExecutionResponse :exec
INSERT INTO execution_responses (execution_id, tenant_id, status, headers, body)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (execution_id) DO NOTHING;

-- name: GetExecutionResponse :one
SELECT * FROM execution_responses WHERE execution_id = $1;

-- name: LastMainOutput :one
-- Items of the node run that finished last with a main output (webhook
-- response mode lastNode).
SELECT o.items FROM node_runs nr
JOIN node_run_outputs o ON (o.node_run_id = nr.id OR o.node_run_id = nr.output_source)
WHERE nr.execution_id = $1 AND nr.status = 'succeeded' AND o.port = 'main'
ORDER BY nr.finished_at DESC, nr.created_at DESC, nr.id DESC
LIMIT 1;
