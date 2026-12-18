-- name: CreateUser :one
INSERT INTO users (id, tenant_id, email, display_name, password_hash, tenant_role, password_changed_at)
VALUES ($1, $2, $3, $4, $5, $6, CASE WHEN $5::text IS NULL THEN NULL ELSE now() END)
RETURNING *;

-- name: GetUser :one
SELECT * FROM users WHERE id = $1;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE email = $1;

-- name: ListUsers :many
SELECT * FROM users ORDER BY email;

-- name: UpdateUser :one
UPDATE users
SET display_name = coalesce(sqlc.narg('display_name'), display_name),
    tenant_role  = coalesce(sqlc.narg('tenant_role'), tenant_role),
    disabled_at  = CASE WHEN sqlc.narg('disabled')::boolean IS NULL THEN disabled_at
                        WHEN sqlc.narg('disabled')::boolean THEN coalesce(disabled_at, now())
                        ELSE NULL END
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: SetPassword :exec
UPDATE users SET password_hash = $2, password_changed_at = now() WHERE id = $1;

-- name: CountActiveOwners :one
SELECT count(*) FROM users WHERE tenant_role = 'owner' AND disabled_at IS NULL;

-- name: InsertToken :one
INSERT INTO api_tokens (id, tenant_id, user_id, kind, name, token_hash, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING id, tenant_id, user_id, kind, name, created_at, expires_at, last_used_at, revoked_at;

-- name: ListPersonalTokens :many
SELECT id, tenant_id, user_id, kind, name, created_at, expires_at, last_used_at, revoked_at
FROM api_tokens WHERE user_id = $1 AND kind = 'personal' AND revoked_at IS NULL
ORDER BY created_at;

-- name: RevokeToken :execrows
UPDATE api_tokens SET revoked_at = now()
WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL;

-- name: RevokeSessions :exec
-- All sessions of a user except one (pass the nil UUID to revoke all).
UPDATE api_tokens SET revoked_at = now()
WHERE user_id = $1 AND kind = 'session' AND revoked_at IS NULL AND id <> sqlc.arg('keep');

-- name: TouchToken :exec
UPDATE api_tokens SET last_used_at = now()
WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute');

-- name: UpsertProjectMember :one
INSERT INTO project_members (tenant_id, project_id, user_id, role) VALUES ($1, $2, $3, $4)
ON CONFLICT (project_id, user_id) DO UPDATE SET role = excluded.role
RETURNING *;

-- name: DeleteProjectMember :execrows
DELETE FROM project_members WHERE project_id = $1 AND user_id = $2;

-- name: ListProjectMembers :many
SELECT m.project_id, m.user_id, m.role, m.created_at, u.email, u.display_name
FROM project_members m JOIN users u ON u.id = m.user_id
WHERE m.project_id = $1 ORDER BY u.email;

-- name: GetProjectRole :one
SELECT role FROM project_members WHERE project_id = $1 AND user_id = $2;

-- name: ListProjectsForMember :many
SELECT p.*, m.role AS member_role FROM projects p
JOIN project_members m ON m.project_id = p.id
WHERE m.user_id = $1 ORDER BY p.name;

-- name: GetProject :one
SELECT * FROM projects WHERE id = $1;

-- name: InsertAgentToken :one
INSERT INTO api_tokens (id, tenant_id, user_id, kind, name, token_hash, expires_at, project_id, capabilities, workflows,
    act_types, act_credentials)
VALUES ($1, $2, $3, 'agent', $4, $5, $6, $7, $8, $9, sqlc.narg('act_types'), sqlc.narg('act_credentials'))
RETURNING id, user_id, name, created_at, expires_at, last_used_at, project_id, capabilities, workflows, act_types, act_credentials;

-- name: ListAgentTokens :many
-- A project's active agent tokens; a nil user lists everyone's.
SELECT t.id, t.user_id, u.email AS issuer_email, t.name, t.created_at, t.expires_at, t.last_used_at, t.project_id, t.capabilities, t.workflows,
    t.act_types, t.act_credentials
FROM api_tokens t JOIN users u ON u.tenant_id = t.tenant_id AND u.id = t.user_id
WHERE t.project_id = $1 AND t.kind = 'agent' AND t.revoked_at IS NULL
  AND (t.expires_at IS NULL OR t.expires_at > now())
  AND (sqlc.arg('user_id')::uuid = '00000000-0000-0000-0000-000000000000' OR t.user_id = sqlc.arg('user_id'))
ORDER BY t.created_at, t.id;

-- name: RevokeAgentToken :execrows
-- Revokes an agent token of a project; a nil user may revoke anyone's.
UPDATE api_tokens SET revoked_at = now()
WHERE id = $1 AND project_id = $2 AND kind = 'agent' AND revoked_at IS NULL
  AND (sqlc.arg('user_id')::uuid = '00000000-0000-0000-0000-000000000000' OR user_id = sqlc.arg('user_id'));

-- name: ProjectWorkflowIDs :many
-- The given workflows that belong to the project (not scratch workflows).
SELECT id FROM workflows WHERE project_id = $1 AND id = ANY(sqlc.arg('ids')::uuid[]) AND test_of IS NULL;

-- name: ActiveTokenOwner :one
-- A token's owner by ID, under the same conditions as authenticate_token.
SELECT t.id AS token_id, t.tenant_id, t.user_id, t.kind, u.tenant_role, t.project_id, t.capabilities, t.workflows,
    t.act_types, t.act_credentials
FROM api_tokens t
JOIN users u ON u.tenant_id = t.tenant_id AND u.id = t.user_id
WHERE t.id = $1
  AND t.revoked_at IS NULL
  AND (t.expires_at IS NULL OR t.expires_at > now())
  AND u.disabled_at IS NULL;
