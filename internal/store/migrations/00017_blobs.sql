-- +goose Up
-- Binary data (ADR 0024): one row per tenant and content hash; the bytes
-- live in the blob backend. blob_refs records which execution's items use
-- a blob; blobs without refs are collected after a grace period.
CREATE TABLE blobs (
    tenant_id  uuid   NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    id         text   NOT NULL CHECK (id ~ '^sha256:[0-9a-f]{64}$'),
    size       bigint NOT NULL CHECK (size >= 0),
    mime_type  text   NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);
CREATE INDEX blobs_created ON blobs (created_at);

CREATE TABLE blob_refs (
    execution_id uuid NOT NULL REFERENCES executions (id) ON DELETE CASCADE,
    tenant_id    uuid NOT NULL,
    blob_id      text NOT NULL,
    PRIMARY KEY (execution_id, blob_id),
    FOREIGN KEY (tenant_id, blob_id) REFERENCES blobs (tenant_id, id)
);
CREATE INDEX blob_refs_blob ON blob_refs (tenant_id, blob_id);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['blobs', 'blob_refs'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant())', t);
    END LOOP;
END $$;

-- Blobs without references older than p_age, across tenants, without
-- locking: each is deleted in a tenant transaction that re-checks.
CREATE FUNCTION unreferenced_blobs(p_age interval, p_limit int)
RETURNS TABLE (tenant_id uuid, blob_id text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT b.tenant_id, b.id FROM blobs b
    WHERE b.created_at < now() - p_age
      AND NOT EXISTS (SELECT 1 FROM blob_refs r WHERE r.tenant_id = b.tenant_id AND r.blob_id = b.id)
    ORDER BY b.created_at
    LIMIT p_limit
$$;
-- +goose StatementEnd
GRANT SELECT ON blobs, blob_refs TO cocon_queue;
REVOKE ALL ON FUNCTION unreferenced_blobs(interval, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION unreferenced_blobs(interval, int) TO cocon_app;
ALTER FUNCTION unreferenced_blobs(interval, int) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION unreferenced_blobs(interval, int);
REVOKE ALL ON blobs, blob_refs FROM cocon_queue;
DROP TABLE blob_refs;
DROP TABLE blobs;
