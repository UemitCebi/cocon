-- +goose Up
-- Agent tokens (ADR 0029): issued by a user for one project with a set of
-- capabilities and an optional list of invocable workflows.
ALTER TABLE api_tokens DROP CONSTRAINT api_tokens_kind_check;
ALTER TABLE api_tokens ADD CONSTRAINT api_tokens_kind_check CHECK (kind IN ('session', 'personal', 'agent'));
ALTER TABLE api_tokens
    ADD COLUMN project_id   uuid NULL,
    ADD COLUMN capabilities text[] NULL,
    ADD COLUMN workflows    uuid[] NULL,
    ADD CONSTRAINT api_tokens_project_fk FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE CASCADE,
    ADD CONSTRAINT api_tokens_agent_scope CHECK (
        (kind = 'agent') = (project_id IS NOT NULL AND capabilities IS NOT NULL AND cardinality(capabilities) > 0)
        AND (kind = 'agent' OR workflows IS NULL)
        AND (capabilities IS NULL OR capabilities <@ ARRAY['invoke', 'diagnose', 'author']::text[]));
CREATE INDEX api_tokens_project ON api_tokens (tenant_id, project_id) WHERE project_id IS NOT NULL;

DROP FUNCTION authenticate_token(bytea);
-- +goose StatementBegin
CREATE FUNCTION authenticate_token(p_hash bytea)
RETURNS TABLE (token_id uuid, tenant_id uuid, user_id uuid, kind text, tenant_role text,
               project_id uuid, capabilities text[], workflows uuid[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT t.id, t.tenant_id, t.user_id, t.kind, u.tenant_role, t.project_id, t.capabilities, t.workflows
    FROM api_tokens t
    JOIN users u ON u.tenant_id = t.tenant_id AND u.id = t.user_id
    WHERE t.token_hash = p_hash
      AND t.revoked_at IS NULL
      AND (t.expires_at IS NULL OR t.expires_at > now())
      AND u.disabled_at IS NULL
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION authenticate_token(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION authenticate_token(bytea) TO cocon_app;
ALTER FUNCTION authenticate_token(bytea) OWNER TO cocon_auth;

-- +goose Down
DROP FUNCTION authenticate_token(bytea);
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
REVOKE ALL ON FUNCTION authenticate_token(bytea) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION authenticate_token(bytea) TO cocon_app;
ALTER FUNCTION authenticate_token(bytea) OWNER TO cocon_auth;
DELETE FROM api_tokens WHERE kind = 'agent';
DROP INDEX api_tokens_project;
ALTER TABLE api_tokens DROP CONSTRAINT api_tokens_agent_scope, DROP CONSTRAINT api_tokens_project_fk,
    DROP COLUMN workflows, DROP COLUMN capabilities, DROP COLUMN project_id;
ALTER TABLE api_tokens DROP CONSTRAINT api_tokens_kind_check;
ALTER TABLE api_tokens ADD CONSTRAINT api_tokens_kind_check CHECK (kind IN ('session', 'personal'));
