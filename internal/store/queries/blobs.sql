-- name: UpsertBlob :exec
-- Locks the row until the writer's transaction ends, so garbage collection
-- cannot delete the file in between; refreshes created_at (the grace period).
INSERT INTO blobs (tenant_id, id, size, mime_type) VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, id) DO UPDATE SET created_at = now();

-- name: GetBlob :one
SELECT * FROM blobs WHERE id = $1;

-- name: CountBlobs :one
SELECT count(*) FROM blobs WHERE id = ANY(sqlc.arg('ids')::text[]);

-- name: InsertBlobRefs :exec
INSERT INTO blob_refs (execution_id, tenant_id, blob_id)
SELECT $1, $2, unnest(sqlc.arg('ids')::text[])
ON CONFLICT DO NOTHING;

-- name: HasBlobRef :one
SELECT EXISTS (SELECT 1 FROM blob_refs WHERE execution_id = $1 AND blob_id = $2);

-- name: DeleteBlobRefs :exec
DELETE FROM blob_refs WHERE execution_id = ANY(sqlc.arg('ids')::uuid[]);

-- name: DeleteUnreferencedBlob :execrows
DELETE FROM blobs b WHERE b.id = $1 AND b.created_at < now() - sqlc.arg('age')::interval
  AND NOT EXISTS (SELECT 1 FROM blob_refs r WHERE r.tenant_id = b.tenant_id AND r.blob_id = b.id);
