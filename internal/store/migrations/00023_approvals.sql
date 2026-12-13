-- +goose Up
-- Approval policies for agent actions (ADR 0031).
CREATE TABLE approval_policies (
    id                 uuid PRIMARY KEY,
    tenant_id          uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id         uuid NOT NULL,
    action             text NOT NULL CHECK (action IN ('publish', 'run', 'deploy')),
    -- Empty: every workflow of the project.
    workflows          uuid[] NOT NULL DEFAULT '{}',
    -- Seconds until a request expires: 1 minute to 30 days, default 24 h.
    expires_after      int NOT NULL DEFAULT 86400 CHECK (expires_after BETWEEN 60 AND 2592000),
    notify_workflow_id uuid NULL,
    updated_by         uuid NOT NULL,
    updated_at         timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE CASCADE,
    UNIQUE (project_id, action)
);
ALTER TABLE approval_policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE approval_policies FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON approval_policies USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());

CREATE TABLE approvals (
    id            uuid PRIMARY KEY,
    tenant_id     uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id    uuid NOT NULL,
    action        text NOT NULL CHECK (action IN ('publish', 'run', 'deploy')),
    workflow_id   uuid NULL,
    token_id      uuid NOT NULL,
    user_id       uuid NOT NULL,
    method        text NOT NULL,
    path          text NOT NULL,
    -- The decoded request; deleted at the decision or expiry.
    request       jsonb NULL,
    -- What the request was checked against (revision, version, plan).
    pin           text NOT NULL,
    summary       jsonb NOT NULL DEFAULT '{}',
    status        text NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'approved', 'failed', 'rejected', 'expired')),
    created_at    timestamptz NOT NULL DEFAULT now(),
    expires_at    timestamptz NOT NULL,
    decided_at    timestamptz NULL,
    decided_by    uuid NULL,
    comment       text NULL,
    result_status int NULL,
    result        jsonb NULL,
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE CASCADE,
    CHECK ((status = 'pending') = (decided_at IS NULL)),
    CHECK (status = 'pending' OR request IS NULL)
);
CREATE INDEX approvals_project ON approvals (tenant_id, project_id, id DESC);
CREATE INDEX approvals_pending ON approvals (expires_at) WHERE status = 'pending';
ALTER TABLE approvals ENABLE ROW LEVEL SECURITY;
ALTER TABLE approvals FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON approvals USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());

-- Notification workflows run in their own mode.
ALTER TABLE executions DROP CONSTRAINT executions_mode_check;
ALTER TABLE executions ADD CONSTRAINT executions_mode_check
    CHECK (mode IN ('manual', 'retry', 'webhook', 'schedule', 'subworkflow', 'error', 'test', 'approval'));

-- Replays of approved requests are audited as children of the approval.
ALTER TABLE audit_events DROP CONSTRAINT audit_events_via_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_via_check CHECK (via IN ('api', 'mcp', 'approval'));

-- Marks expired requests and drops their stored request, and deletes
-- decided approvals older than the tenant's audit retention, across
-- tenants (retention only). Returns the rows touched.
-- +goose StatementBegin
CREATE FUNCTION prune_approvals(p_limit int) RETURNS int
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public AS $$
DECLARE
    expired int;
    gone int;
BEGIN
    WITH due AS (
        SELECT id FROM approvals WHERE status = 'pending' AND expires_at <= now()
        ORDER BY expires_at LIMIT p_limit FOR UPDATE SKIP LOCKED
    )
    UPDATE approvals a SET status = 'expired', decided_at = a.expires_at, request = NULL
    FROM due WHERE a.id = due.id;
    GET DIAGNOSTICS expired = ROW_COUNT;

    WITH due AS (
        SELECT a.id FROM approvals a JOIN tenants t ON t.id = a.tenant_id
        WHERE a.status <> 'pending' AND t.audit_retention_days IS NOT NULL
          AND a.decided_at < now() - make_interval(days => t.audit_retention_days)
        ORDER BY a.decided_at LIMIT p_limit
    )
    DELETE FROM approvals a USING due WHERE a.id = due.id;
    GET DIAGNOSTICS gone = ROW_COUNT;
    RETURN expired + gone;
END $$;
-- +goose StatementEnd
GRANT SELECT, UPDATE, DELETE ON approvals TO cocon_queue;
REVOKE ALL ON FUNCTION prune_approvals(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION prune_approvals(int) TO cocon_app;
ALTER FUNCTION prune_approvals(int) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION prune_approvals(int);
-- The guard trigger lets only retention delete audit events.
ALTER TABLE audit_events DISABLE TRIGGER audit_events_guard;
DELETE FROM audit_events WHERE via = 'approval';
ALTER TABLE audit_events ENABLE TRIGGER audit_events_guard;
ALTER TABLE audit_events DROP CONSTRAINT audit_events_via_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_via_check CHECK (via IN ('api', 'mcp'));
DELETE FROM executions WHERE mode = 'approval';
ALTER TABLE executions DROP CONSTRAINT executions_mode_check;
ALTER TABLE executions ADD CONSTRAINT executions_mode_check
    CHECK (mode IN ('manual', 'retry', 'webhook', 'schedule', 'subworkflow', 'error', 'test'));
DROP TABLE approvals;
DROP TABLE approval_policies;
