-- name: UpsertApprovalPolicy :one
INSERT INTO approval_policies (id, tenant_id, project_id, action, workflows, expires_after, notify_workflow_id, updated_by, node_types)
VALUES ($1, $2, $3, $4, $5, $6, sqlc.narg('notify_workflow_id'), $7, sqlc.arg('node_types'))
ON CONFLICT (project_id, action) DO UPDATE
SET workflows = EXCLUDED.workflows, node_types = EXCLUDED.node_types, expires_after = EXCLUDED.expires_after,
    notify_workflow_id = EXCLUDED.notify_workflow_id, updated_by = EXCLUDED.updated_by, updated_at = now()
RETURNING *;

-- name: ListApprovalPolicies :many
SELECT * FROM approval_policies WHERE project_id = $1 ORDER BY action;

-- name: GetApprovalPolicy :one
SELECT * FROM approval_policies WHERE project_id = $1 AND action = $2;

-- name: DeleteApprovalPolicy :execrows
DELETE FROM approval_policies WHERE project_id = $1 AND action = $2;

-- name: InsertApproval :one
INSERT INTO approvals (id, tenant_id, project_id, action, workflow_id, token_id, user_id, method, path, request, pin, summary, expires_at)
VALUES ($1, $2, $3, $4, sqlc.narg('workflow_id'), $5, $6, $7, $8, $9, $10, $11, $12)
RETURNING *;

-- name: GetApproval :one
SELECT * FROM approvals WHERE id = $1;

-- name: GetPendingApprovalForUpdate :one
SELECT * FROM approvals WHERE id = $1 AND status = 'pending' AND expires_at > now() FOR UPDATE;

-- name: DecideApproval :one
UPDATE approvals
SET status = $2, decided_at = now(), decided_by = $3, comment = sqlc.narg('comment'), request = NULL
WHERE id = $1 AND status = 'pending' AND expires_at > now()
RETURNING *;

-- name: SetApprovalResult :exec
UPDATE approvals SET status = $2, result_status = $3, result = $4 WHERE id = $1 AND status = 'approved';

-- name: ListApprovals :many
SELECT * FROM approvals
WHERE project_id = $1
  AND (sqlc.narg('token_id')::uuid IS NULL OR token_id = sqlc.narg('token_id'))
  AND (sqlc.narg('status')::text IS NULL
       OR (CASE WHEN status = 'pending' AND expires_at <= now() THEN 'expired' ELSE status END) = sqlc.narg('status'))
  AND (sqlc.narg('before')::uuid IS NULL OR id < sqlc.narg('before'))
ORDER BY id DESC
LIMIT $2;
