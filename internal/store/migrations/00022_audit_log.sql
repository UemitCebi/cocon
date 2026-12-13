-- +goose Up
-- Append-only audit log (ADR 0030).
CREATE TABLE audit_events (
    id             uuid PRIMARY KEY,
    tenant_id      uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    parent_id      uuid NULL,
    created_at     timestamptz NOT NULL DEFAULT clock_timestamp(),
    finished_at    timestamptz NULL,
    user_id        uuid NOT NULL,
    token_id       uuid NOT NULL,
    token_kind     text NOT NULL,
    capabilities   text[] NULL,
    project_id     uuid NULL,
    via            text NOT NULL CHECK (via IN ('api', 'mcp')),
    action         text NOT NULL,
    targets        jsonb NOT NULL DEFAULT '{}',
    request_sha256 bytea NULL CHECK (length(request_sha256) = 32),
    request_bytes  bigint NULL,
    status         int NULL,
    error_code     text NULL,
    error          text NULL
);
-- IDs are UUIDv7: ordering by ID is ordering by time.
CREATE INDEX audit_events_tenant ON audit_events (tenant_id, id DESC);
CREATE INDEX audit_events_project ON audit_events (tenant_id, project_id, id DESC) WHERE project_id IS NOT NULL;
CREATE INDEX audit_events_created ON audit_events (created_at);
ALTER TABLE audit_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_events FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON audit_events USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());

-- The app inserts, reads, and completes rows; it never deletes them or
-- changes what happened.
REVOKE UPDATE, DELETE ON audit_events FROM cocon_app;
GRANT UPDATE (finished_at, project_id, targets, request_sha256, request_bytes, status, error_code, error) ON audit_events TO cocon_app;

-- +goose StatementBegin
CREATE FUNCTION audit_events_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF current_user <> 'cocon_queue' THEN
            RAISE EXCEPTION 'audit events are deleted by retention only';
        END IF;
        RETURN OLD;
    END IF;
    IF OLD.finished_at IS NOT NULL THEN
        RAISE EXCEPTION 'audit event % is complete and cannot change', OLD.id;
    END IF;
    IF OLD.project_id IS NOT NULL AND NEW.project_id IS DISTINCT FROM OLD.project_id THEN
        RAISE EXCEPTION 'the project of audit event % is set', OLD.id;
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER audit_events_guard BEFORE UPDATE OR DELETE ON audit_events
    FOR EACH ROW EXECUTE FUNCTION audit_events_guard();

ALTER TABLE tenants ADD COLUMN audit_retention_days int NULL DEFAULT 365 CHECK (audit_retention_days > 0);

-- Deletes up to p_limit audit events older than their tenant's audit
-- retention, across tenants (retention only).
-- +goose StatementBegin
CREATE FUNCTION prune_audit_events(p_limit int) RETURNS int
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
    WITH due AS (
        SELECT a.id FROM audit_events a JOIN tenants t ON t.id = a.tenant_id
        WHERE t.audit_retention_days IS NOT NULL
          AND a.created_at < now() - make_interval(days => t.audit_retention_days)
        ORDER BY a.created_at
        LIMIT p_limit
    ), gone AS (
        DELETE FROM audit_events a USING due WHERE a.id = due.id RETURNING 1
    )
    SELECT count(*)::int FROM gone
$$;
-- +goose StatementEnd
GRANT SELECT, DELETE ON audit_events TO cocon_queue;
REVOKE ALL ON FUNCTION prune_audit_events(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION prune_audit_events(int) TO cocon_app;
ALTER FUNCTION prune_audit_events(int) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION prune_audit_events(int);
ALTER TABLE tenants DROP COLUMN audit_retention_days;
DROP TABLE audit_events;
DROP FUNCTION audit_events_guard();
