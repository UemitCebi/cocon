-- +goose Up
-- Activation and webhooks (ADR 0023).
ALTER TABLE workflows ADD COLUMN active boolean NOT NULL DEFAULT false;

-- One row per webhook trigger node of a workflow, synced from the published
-- version. generated_path is created once and kept, so a webhook without an
-- explicit path keeps its URL across versions and deactivation.
CREATE TABLE webhooks (
    tenant_id      uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    workflow_id    uuid NOT NULL REFERENCES workflows (id) ON DELETE CASCADE,
    node_id        text NOT NULL,
    method         text NOT NULL,
    path           text NOT NULL,
    generated_path text NOT NULL,
    active         boolean NOT NULL DEFAULT false,
    PRIMARY KEY (workflow_id, node_id)
);
CREATE UNIQUE INDEX webhooks_route ON webhooks (tenant_id, method, path) WHERE active;

-- Deduplication of webhook deliveries by a request header (24 h).
CREATE TABLE webhook_deliveries (
    tenant_id    uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    workflow_id  uuid NOT NULL REFERENCES workflows (id) ON DELETE CASCADE,
    node_id      text NOT NULL,
    key          text NOT NULL,
    execution_id uuid NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (workflow_id, node_id, key)
);
CREATE INDEX webhook_deliveries_created ON webhook_deliveries (created_at);

-- The answer of a Respond to Webhook node (first one wins).
CREATE TABLE execution_responses (
    execution_id uuid PRIMARY KEY REFERENCES executions (id) ON DELETE CASCADE,
    tenant_id    uuid NOT NULL,
    status       int  NOT NULL CHECK (status BETWEEN 100 AND 599),
    headers      jsonb NOT NULL DEFAULT '{}',
    body         bytea NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT clock_timestamp()
);

-- +goose StatementBegin
DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['webhooks', 'webhook_deliveries', 'execution_responses'] LOOP
        EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
        EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
        EXECUTE format('CREATE POLICY tenant_isolation ON %I USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant())', t);
    END LOOP;
END $$;
-- +goose StatementEnd

-- API processes waiting for a webhook answer listen here: the payload is the
-- execution id, sent when a response is stored or the execution finishes.
-- +goose StatementBegin
CREATE FUNCTION notify_execution_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('cocon_execution_events', NEW.execution_id::text);
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER execution_responses_notify AFTER INSERT ON execution_responses
    FOR EACH ROW EXECUTE FUNCTION notify_execution_event();

-- +goose StatementBegin
CREATE FUNCTION notify_execution_finished() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('cocon_execution_events', NEW.id::text);
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER executions_notify_finished AFTER UPDATE OF status ON executions
    FOR EACH ROW WHEN (NEW.status IN ('succeeded', 'failed', 'cancelled') AND OLD.status IS DISTINCT FROM NEW.status)
    EXECUTE FUNCTION notify_execution_finished();

-- Webhook requests arrive without a tenant context: the route is resolved
-- across tenants here, everything after runs with RLS.
-- +goose StatementBegin
CREATE FUNCTION resolve_webhook(p_tenant_slug text, p_method text, p_path text)
RETURNS TABLE (tenant_id uuid, workflow_id uuid, node_id text)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT h.tenant_id, h.workflow_id, h.node_id
    FROM webhooks h
    JOIN tenants t ON t.id = h.tenant_id
    JOIN workflows w ON w.id = h.workflow_id
    WHERE t.slug = p_tenant_slug AND h.method = p_method AND h.path = p_path
      AND h.active AND w.active AND w.published_version_id IS NOT NULL
$$;
-- +goose StatementEnd

-- Deletes deduplication keys older than p_age across tenants (scheduler role).
-- +goose StatementBegin
CREATE FUNCTION purge_webhook_deliveries(p_age interval) RETURNS bigint
LANGUAGE sql SECURITY DEFINER SET search_path = public AS $$
    WITH d AS (DELETE FROM webhook_deliveries WHERE created_at < now() - p_age RETURNING 1)
    SELECT count(*) FROM d
$$;
-- +goose StatementEnd

GRANT SELECT ON webhooks, workflows TO cocon_queue;
GRANT SELECT, DELETE ON webhook_deliveries TO cocon_queue;
REVOKE ALL ON FUNCTION resolve_webhook(text, text, text), purge_webhook_deliveries(interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION resolve_webhook(text, text, text), purge_webhook_deliveries(interval) TO cocon_app;
ALTER FUNCTION resolve_webhook(text, text, text) OWNER TO cocon_queue;
ALTER FUNCTION purge_webhook_deliveries(interval) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION purge_webhook_deliveries(interval);
DROP FUNCTION resolve_webhook(text, text, text);
REVOKE ALL ON webhooks, workflows, webhook_deliveries FROM cocon_queue;
DROP TRIGGER executions_notify_finished ON executions;
DROP FUNCTION notify_execution_finished();
DROP TABLE execution_responses;
DROP FUNCTION notify_execution_event();
DROP TABLE webhook_deliveries;
DROP TABLE webhooks;
ALTER TABLE workflows DROP COLUMN active;
