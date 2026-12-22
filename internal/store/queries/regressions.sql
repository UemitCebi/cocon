-- name: LockForRegression :one
-- The workflow whose published version this execution failed, if a failure
-- can flag it: it does an agent task, is not flagged yet, and the run is
-- neither a test nor older than the last clearing. Locked, so that
-- concurrent failures count each other.
SELECT w.id, w.project_id, w.task::text AS task, w.regression_since, e.version_id,
    coalesce(CASE WHEN jsonb_typeof(v.definition -> 'settings' -> 'regressedAfter') = 'number'
        THEN (v.definition -> 'settings' ->> 'regressedAfter')::int END, 1)::int AS regressed_after,
    p.notify_workflow_id
FROM executions e
JOIN workflows w ON w.id = e.workflow_id
JOIN workflow_versions v ON v.workflow_id = e.workflow_id AND v.id = e.version_id
JOIN projects p ON p.id = w.project_id
WHERE e.id = $1 AND e.status = 'failed' AND e.mode <> 'test' AND e.version_id = w.published_version_id
  AND w.task IS NOT NULL AND w.regressed_at IS NULL
  AND (w.regression_since IS NULL OR e.created_at > w.regression_since)
  AND NOT EXISTS (SELECT 1 FROM executions pe WHERE pe.id = e.parent_execution_id AND pe.mode = 'test')
FOR NO KEY UPDATE OF w;

-- name: FailuresInARow :one
-- How many of the version's newest finished runs failed, up to a limit.
SELECT count(*) FILTER (WHERE r.status = 'failed')::int
FROM (
    SELECT e.status FROM executions e
    WHERE e.workflow_id = $1 AND e.version_id = $2 AND e.mode <> 'test' AND e.status IN ('succeeded', 'failed')
      AND (sqlc.narg('since')::timestamptz IS NULL OR e.created_at > sqlc.narg('since'))
    ORDER BY e.id DESC LIMIT sqlc.arg('max_rows')
) r;

-- name: FlagRegressed :exec
UPDATE workflows SET regressed_at = now(), regressed_execution_id = $2, regressed_failures = $3 WHERE id = $1;

-- name: ClearRegression :execrows
UPDATE workflows SET regressed_at = NULL, regressed_execution_id = NULL, regressed_failures = 0, regression_since = now()
WHERE id = $1 AND regressed_at IS NOT NULL;

-- name: QueueRegressionNotice :exec
INSERT INTO regression_notices (execution_id, tenant_id, notify_workflow_id, task, failures)
VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING;

-- name: LockRegressionNotice :one
SELECT * FROM regression_notices WHERE execution_id = $1 AND handled_at IS NULL
FOR UPDATE SKIP LOCKED;

-- name: RegressionNoticeHandled :exec
UPDATE regression_notices SET handled_at = now(), notify_execution_id = sqlc.narg(notify_execution_id), failure = sqlc.narg(failure)
WHERE execution_id = $1;

-- name: SetProjectNotifyWorkflow :one
UPDATE projects SET notify_workflow_id = sqlc.narg('notify_workflow_id') WHERE id = $1 RETURNING *;
