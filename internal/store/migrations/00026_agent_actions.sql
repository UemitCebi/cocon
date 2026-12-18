-- +goose Up
-- Agents act through cocon (ADR 0045, step 1): the act capability, limited
-- to node types and credential names (empty: none), runs one node as an
-- execution of mode 'agent' in a hidden per-project workflow, grouped into
-- traces by an agent-given task.
ALTER TABLE api_tokens
    ADD COLUMN act_types       text[] NULL,
    ADD COLUMN act_credentials text[] NULL,
    DROP CONSTRAINT api_tokens_agent_scope,
    ADD CONSTRAINT api_tokens_agent_scope CHECK (
        (kind = 'agent') = (project_id IS NOT NULL AND capabilities IS NOT NULL AND cardinality(capabilities) > 0)
        AND (kind = 'agent' OR (workflows IS NULL AND act_types IS NULL AND act_credentials IS NULL))
        AND (capabilities IS NULL OR capabilities <@ ARRAY['invoke', 'diagnose', 'author', 'act']::text[]));

DROP FUNCTION authenticate_token(bytea);
-- +goose StatementBegin
CREATE FUNCTION authenticate_token(p_hash bytea)
RETURNS TABLE (token_id uuid, tenant_id uuid, user_id uuid, kind text, tenant_role text,
               project_id uuid, capabilities text[], workflows uuid[], act_types text[], act_credentials text[])
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT t.id, t.tenant_id, t.user_id, t.kind, u.tenant_role, t.project_id, t.capabilities, t.workflows,
           t.act_types, t.act_credentials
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

ALTER TABLE executions DROP CONSTRAINT executions_mode_check;
ALTER TABLE executions ADD CONSTRAINT executions_mode_check
    CHECK (mode IN ('manual', 'retry', 'webhook', 'schedule', 'subworkflow', 'error', 'test', 'approval', 'agent'));

-- One attempt of an agent at a task. Closed by the agent (succeeded,
-- failed) or, 24 hours after its last call, by retention (abandoned).
CREATE TABLE agent_traces (
    id           uuid PRIMARY KEY,
    tenant_id    uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id   uuid NOT NULL,
    task         text NOT NULL,
    token_id     uuid NOT NULL,
    user_id      uuid NOT NULL,
    status       text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'succeeded', 'failed', 'abandoned')),
    note         text NULL,
    calls        int NOT NULL DEFAULT 0,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_call_at timestamptz NOT NULL DEFAULT now(),
    ended_at     timestamptz NULL,
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE CASCADE,
    CHECK ((status = 'open') = (ended_at IS NULL))
);
CREATE INDEX agent_traces_task ON agent_traces (tenant_id, project_id, task, id DESC);
CREATE INDEX agent_traces_open ON agent_traces (last_call_at) WHERE status = 'open';
ALTER TABLE agent_traces ENABLE ROW LEVEL SECURITY;
ALTER TABLE agent_traces FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON agent_traces USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());

-- The calls of a trace are its executions, in ID (time) order.
ALTER TABLE executions ADD COLUMN trace_id uuid NULL REFERENCES agent_traces (id) ON DELETE SET NULL;
CREATE INDEX executions_trace ON executions (trace_id, id) WHERE trace_id IS NOT NULL;

-- Closes traces without a call for 24 hours as abandoned, across tenants
-- (retention only). Returns the traces closed.
-- +goose StatementBegin
CREATE FUNCTION abandon_traces(p_limit int) RETURNS int
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
    WITH due AS (
        SELECT id FROM agent_traces
        WHERE status = 'open' AND last_call_at < now() - interval '24 hours'
        ORDER BY last_call_at LIMIT p_limit FOR UPDATE SKIP LOCKED
    ), done AS (
        UPDATE agent_traces t SET status = 'abandoned', ended_at = now()
        FROM due WHERE t.id = due.id
        RETURNING 1
    )
    SELECT count(*)::int FROM done
$$;
-- +goose StatementEnd
GRANT SELECT, UPDATE ON agent_traces TO cocon_queue;
REVOKE ALL ON FUNCTION abandon_traces(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION abandon_traces(int) TO cocon_app;
ALTER FUNCTION abandon_traces(int) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION abandon_traces(int);
DELETE FROM executions WHERE mode = 'agent';
DROP INDEX executions_trace;
ALTER TABLE executions DROP COLUMN trace_id;
DROP TABLE agent_traces;
ALTER TABLE executions DROP CONSTRAINT executions_mode_check;
ALTER TABLE executions ADD CONSTRAINT executions_mode_check
    CHECK (mode IN ('manual', 'retry', 'webhook', 'schedule', 'subworkflow', 'error', 'test', 'approval'));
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
ALTER TABLE api_tokens DROP CONSTRAINT api_tokens_agent_scope;
-- Tokens with act lose it and are revoked; those with only act go.
DELETE FROM api_tokens WHERE kind = 'agent' AND capabilities = ARRAY['act']::text[];
UPDATE api_tokens SET revoked_at = coalesce(revoked_at, now()), capabilities = array_remove(capabilities, 'act')
    WHERE 'act' = ANY(capabilities);
ALTER TABLE api_tokens
    DROP COLUMN act_credentials,
    DROP COLUMN act_types,
    ADD CONSTRAINT api_tokens_agent_scope CHECK (
        (kind = 'agent') = (project_id IS NOT NULL AND capabilities IS NOT NULL AND cardinality(capabilities) > 0)
        AND (kind = 'agent' OR workflows IS NULL)
        AND (capabilities IS NULL OR capabilities <@ ARRAY['invoke', 'diagnose', 'author']::text[]));
