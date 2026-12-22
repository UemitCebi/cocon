-- name: GetTenantKey :one
SELECT * FROM tenant_keys WHERE tenant_id = $1;

-- name: InsertTenantKey :one
-- Concurrent first use: the loser's insert is a no-op and it reads the winner's key.
INSERT INTO tenant_keys (id, tenant_id, wrapped_key, master_key_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id) DO NOTHING
RETURNING *;

-- name: InsertCredential :one
INSERT INTO credentials (id, tenant_id, project_id, name, type, tenant_key_id, ciphertext, wrapped_key)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id, tenant_id, project_id, name, type, created_at, updated_at;

-- name: UpdateCredentialData :execrows
UPDATE credentials
SET ciphertext = $2, wrapped_key = $3, tenant_key_id = $4, updated_at = now()
WHERE id = $1;

-- name: RenameCredential :execrows
UPDATE credentials SET name = $2, updated_at = now() WHERE id = $1;

-- name: DeleteCredential :execrows
DELETE FROM credentials WHERE id = $1;

-- name: ListCredentials :many
-- Metadata only: secrets never leave the store through listings.
SELECT id, tenant_id, project_id, name, type, created_at, updated_at
FROM credentials WHERE project_id = $1 ORDER BY name;

-- name: GetCredentialSealed :one
SELECT * FROM credentials WHERE id = $1;

-- name: GetCredentialForWorkflow :one
-- A workflow may only use credentials of its own project.
SELECT c.* FROM credentials c
JOIN workflows w ON w.project_id = c.project_id
WHERE c.id = $1 AND w.id = $2;

-- name: GetCredentialMeta :one
SELECT id, tenant_id, project_id, name, type, created_at, updated_at FROM credentials WHERE id = $1;

-- name: GetTenantKeyForUpdate :one
-- Master key rotation: locks the key so a concurrent rotation waits.
SELECT * FROM tenant_keys WHERE tenant_id = $1 FOR UPDATE;

-- name: RewrapTenantKey :execrows
-- Master key rotation: the tenant key itself (and so every credential) is unchanged.
UPDATE tenant_keys SET wrapped_key = $2, master_key_id = $3 WHERE id = $1;

-- name: LockOAuthCredential :one
-- Re-read the grant under a row lock before rotating a refresh token.
SELECT * FROM credentials
WHERE id = $1 AND type = 'oauth2AuthorizationCode'
FOR UPDATE;
