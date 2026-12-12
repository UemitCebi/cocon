-- +goose Up
-- Envelope encryption (ADR 0018): one active tenant key per tenant, wrapped
-- by the installation master key; credentials sealed with a per-credential
-- data key wrapped by the tenant key. No plaintext secrets in the database.
CREATE TABLE tenant_keys (
    id            uuid PRIMARY KEY,
    tenant_id     uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    wrapped_key   bytea NOT NULL,
    master_key_id text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);
-- One key per tenant for now; rotation adds a status column later.
CREATE UNIQUE INDEX tenant_keys_tenant ON tenant_keys (tenant_id);

CREATE TABLE credentials (
    id            uuid PRIMARY KEY,
    tenant_id     uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id    uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name          text NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    type          text NOT NULL CHECK (type ~ '^[a-zA-Z][a-zA-Z0-9]{0,63}$'),
    tenant_key_id uuid NOT NULL REFERENCES tenant_keys (id),
    ciphertext    bytea NOT NULL,
    wrapped_key   bytea NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, name)
);
CREATE INDEX credentials_tenant ON credentials (tenant_id, project_id);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['tenant_keys', 'credentials'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant())', t);
    END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TABLE credentials;
DROP TABLE tenant_keys;
