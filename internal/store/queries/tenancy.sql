-- name: CreateTenant :one
INSERT INTO tenants (id, slug, name) VALUES ($1, $2, $3)
RETURNING *;

-- name: GetTenantBySlug :one
SELECT * FROM tenants WHERE slug = $1;

-- name: CreateProject :one
-- tenant_id must equal the transaction's tenant; RLS (WITH CHECK) enforces it.
INSERT INTO projects (id, tenant_id, name) VALUES ($1, $2, $3)
RETURNING *;

-- name: ListProjects :many
SELECT * FROM projects ORDER BY name;

-- name: GetProjectByName :one
SELECT * FROM projects WHERE name = $1;

-- name: GetTenant :one
SELECT * FROM tenants WHERE id = $1;

-- name: ListTenantIDs :many
SELECT id FROM tenants ORDER BY id;
