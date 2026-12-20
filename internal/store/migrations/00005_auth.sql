-- +goose Up
-- Users, API tokens and project memberships (ADR 0019). Requires the role
-- cocon_auth (deploy/postgres/roles.psql); on databases initialized
-- before it existed, create it first as the database admin:
--   CREATE ROLE cocon_auth NOLOGIN;
--   GRANT cocon_auth TO cocon_owner;
--   GRANT USAGE, CREATE ON SCHEMA public TO cocon_auth;
-- +goose StatementBegin
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'cocon_auth') THEN
        RAISE EXCEPTION 'role cocon_auth is missing: CREATE ROLE cocon_auth NOLOGIN; GRANT cocon_auth TO cocon_owner; GRANT USAGE, CREATE ON SCHEMA public TO cocon_auth; (see deploy/postgres/roles.psql)';
    END IF;
END
$$;
-- +goose StatementEnd

CREATE TABLE users (
    id                  uuid PRIMARY KEY,
    tenant_id           uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    email               text NOT NULL CHECK (email = lower(email) AND email LIKE '%_@_%'),
    display_name        text NOT NULL DEFAULT '',
    password_hash       text NULL,
    tenant_role         text NOT NULL CHECK (tenant_role IN ('owner', 'admin', 'member')),
    disabled_at         timestamptz NULL,
    password_changed_at timestamptz NULL,
    created_at          timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, email),
    UNIQUE (tenant_id, id)
);

CREATE TABLE api_tokens (
    id           uuid PRIMARY KEY,
    tenant_id    uuid NOT NULL,
    user_id      uuid NOT NULL,
    kind         text NOT NULL CHECK (kind IN ('session', 'personal')),
    name         text NOT NULL DEFAULT '',
    token_hash   bytea NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NULL,
    last_used_at timestamptz NULL,
    revoked_at   timestamptz NULL,
    FOREIGN KEY (tenant_id, user_id) REFERENCES users (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX api_tokens_user ON api_tokens (tenant_id, user_id);

ALTER TABLE projects ADD UNIQUE (tenant_id, id);
CREATE TABLE project_members (
    tenant_id  uuid NOT NULL,
    project_id uuid NOT NULL,
    user_id    uuid NOT NULL,
    role       text NOT NULL CHECK (role IN ('admin', 'editor', 'runner', 'viewer')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, user_id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, user_id) REFERENCES users (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX project_members_user ON project_members (tenant_id, user_id);

ALTER TABLE users ENABLE ROW LEVEL SECURITY;
ALTER TABLE users FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON users
    USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());
ALTER TABLE api_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE api_tokens FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON api_tokens
    USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());
ALTER TABLE project_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_members FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON project_members
    USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());

-- Resolves a token hash before any tenant context exists. Returns a row only
-- for a token that is neither revoked nor expired and whose user is enabled.
-- Owned by cocon_auth (BYPASSRLS); cocon_app may only execute it.
-- +goose StatementBegin
CREATE FUNCTION authenticate_token(p_hash bytea)
RETURNS TABLE (token_id uuid, tenant_id uuid, user_id uuid, kind text, tenant_role text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT t.id, t.tenant_id, t.user_id, t.kind, u.tenant_role
    FROM api_tokens t
    JOIN users u ON u.tenant_id = t.tenant_id AND u.id = t.user_id
    WHERE t.token_hash = p_hash
      AND t.revoked_at IS NULL
      AND (t.expires_at IS NULL OR t.expires_at > now())
      AND u.disabled_at IS NULL
$$;
-- +goose StatementEnd
GRANT SELECT ON api_tokens, users TO cocon_auth;
GRANT CREATE ON SCHEMA public TO cocon_auth; -- required to own a function in public
REVOKE ALL ON FUNCTION authenticate_token(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION authenticate_token(bytea) TO cocon_app;
ALTER FUNCTION authenticate_token(bytea) OWNER TO cocon_auth;

-- +goose Down
DROP FUNCTION authenticate_token(bytea);
REVOKE ALL ON api_tokens, users FROM cocon_auth;
REVOKE CREATE ON SCHEMA public FROM cocon_auth;
DROP TABLE project_members;
ALTER TABLE projects DROP CONSTRAINT projects_tenant_id_id_key;
DROP TABLE api_tokens;
DROP TABLE users;
