-- name: InsertAuditEvent :exec
INSERT INTO audit_events (id, tenant_id, parent_id, user_id, token_id, token_kind, capabilities, project_id, via, action, targets)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: FinishAuditEvent :execrows
UPDATE audit_events
SET finished_at = clock_timestamp(), project_id = coalesce(project_id, sqlc.narg('project_id')), targets = $2,
    request_sha256 = $3, request_bytes = $4, status = $5, error_code = $6, error = $7
WHERE id = $1 AND finished_at IS NULL;

-- name: ListAuditEvents :many
-- Newest first (IDs are UUIDv7); a nil project lists the tenant. The
-- cursor is the last row's ID.
SELECT * FROM audit_events
WHERE (sqlc.narg('project_id')::uuid IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('user_id')::uuid IS NULL OR user_id = sqlc.narg('user_id'))
  AND (sqlc.narg('token_id')::uuid IS NULL OR token_id = sqlc.narg('token_id'))
  AND (sqlc.narg('via')::text IS NULL OR via = sqlc.narg('via'))
  AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
  AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
  AND (sqlc.narg('before')::uuid IS NULL OR id < sqlc.narg('before'))
ORDER BY id DESC
LIMIT $1;
