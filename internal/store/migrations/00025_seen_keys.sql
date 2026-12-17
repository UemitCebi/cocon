-- +goose Up
-- Keys that core.dedupe has seen, per workflow and scope (ADR 0040). Saved
-- with the workflow state when an execution succeeds; kept until expires_at.
CREATE TABLE workflow_seen_keys (
    workflow_id uuid NOT NULL REFERENCES workflows (id) ON DELETE CASCADE,
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    scope       text NOT NULL,
    key_hash    bytea NOT NULL, -- SHA-256 of the key
    expires_at  timestamptz NOT NULL,
    PRIMARY KEY (workflow_id, scope, key_hash)
);
CREATE INDEX workflow_seen_keys_expires ON workflow_seen_keys (expires_at);
ALTER TABLE workflow_seen_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE workflow_seen_keys FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON workflow_seen_keys USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());

-- retention, across tenants (retention only).
-- +goose StatementBegin
CREATE FUNCTION prune_seen_keys(p_limit int) RETURNS int
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
    WITH due AS (
        SELECT workflow_id, scope, key_hash FROM workflow_seen_keys
        WHERE expires_at < now()
        ORDER BY expires_at
        LIMIT p_limit
    ), gone AS (
        DELETE FROM workflow_seen_keys k USING due
        WHERE k.workflow_id = due.workflow_id AND k.scope = due.scope AND k.key_hash = due.key_hash
        RETURNING 1
    )
    SELECT count(*)::int FROM gone
$$;
-- +goose StatementEnd
GRANT SELECT, DELETE ON workflow_seen_keys TO cocon_queue;
REVOKE ALL ON FUNCTION prune_seen_keys(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION prune_seen_keys(int) TO cocon_app;
ALTER FUNCTION prune_seen_keys(int) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION prune_seen_keys(int);
DROP TABLE workflow_seen_keys;
