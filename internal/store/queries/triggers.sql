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
SELECT o.items, o.items_blob FROM node_runs nr
JOIN node_run_outputs o ON (o.node_run_id = nr.id OR o.node_run_id = nr.output_source)
WHERE nr.execution_id = $1 AND nr.status = 'succeeded' AND o.port = 'main'
ORDER BY nr.finished_at DESC, nr.created_at DESC, nr.id DESC
LIMIT 1;

-- name: DeleteStaleSchedules :exec
DELETE FROM schedules WHERE workflow_id = $1 AND NOT (node_id = ANY(sqlc.arg('keep')::text[]));

-- name: DeleteSchedules :exec
DELETE FROM schedules WHERE workflow_id = $1;

-- name: UpsertSchedule :exec
-- A changed spec or time zone takes the new next_run_at; otherwise the
-- schedule keeps its rhythm.
INSERT INTO schedules (tenant_id, workflow_id, node_id, spec, timezone, overlap, next_run_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (workflow_id, node_id) DO UPDATE
SET spec = excluded.spec, timezone = excluded.timezone, overlap = excluded.overlap,
    next_run_at = CASE WHEN schedules.spec = excluded.spec AND schedules.timezone = excluded.timezone
                       THEN schedules.next_run_at ELSE excluded.next_run_at END;

-- name: ListSchedules :many
SELECT * FROM schedules WHERE workflow_id = $1 ORDER BY node_id;

-- name: LockDueSchedule :one
SELECT * FROM schedules
WHERE workflow_id = $1 AND node_id = $2 AND next_run_at <= now()
FOR UPDATE SKIP LOCKED;

-- name: AdvanceSchedule :exec
UPDATE schedules SET next_run_at = $3 WHERE workflow_id = $1 AND node_id = $2;

-- name: ScheduleFired :exec
UPDATE schedules SET next_run_at = $3, last_execution_id = $4, last_run_at = now()
WHERE workflow_id = $1 AND node_id = $2;

-- name: QueueErrorTrigger :exec
-- Called in the transaction that finished the execution (ADR 0024). Error
-- runs and test runs (ADR 0028) never trigger an error workflow.
INSERT INTO error_triggers (execution_id, tenant_id, error_workflow_id)
SELECT e.id, e.tenant_id, (v.definition -> 'settings' ->> 'errorWorkflow')::uuid
FROM executions e
JOIN workflow_versions v ON v.workflow_id = e.workflow_id AND v.id = e.version_id
WHERE e.id = $1 AND e.status = 'failed' AND e.mode NOT IN ('error', 'test')
  AND (v.definition -> 'settings' ->> 'errorWorkflow') ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
ON CONFLICT DO NOTHING;

-- name: LockErrorTrigger :one
SELECT * FROM error_triggers WHERE execution_id = $1 AND handled_at IS NULL
FOR UPDATE SKIP LOCKED;

-- name: ErrorTriggerHandled :exec
UPDATE error_triggers SET handled_at = now(), error_execution_id = sqlc.narg(error_execution_id), failure = sqlc.narg(failure)
WHERE execution_id = $1;

-- name: GetErrorTrigger :one
SELECT * FROM error_triggers WHERE execution_id = $1;

-- name: LastFailedNode :one
SELECT node_id, error FROM node_runs
WHERE execution_id = $1 AND status IN ('failed', 'interrupted')
ORDER BY finished_at DESC NULLS LAST, created_at DESC
LIMIT 1;
