-- +goose Up
-- saveData and tenant retention (ADR 0024). Definer functions only list
-- candidates across tenants; pruning and deleting happen in tenant
-- transactions under RLS.
ALTER TABLE tenants
    ADD COLUMN data_retention_days      int NULL DEFAULT 30 CHECK (data_retention_days > 0),
    ADD COLUMN execution_retention_days int NULL DEFAULT 90 CHECK (execution_retention_days > 0);
ALTER TABLE executions ADD COLUMN data_pruned_at timestamptz NULL;
CREATE INDEX executions_unpruned ON executions (finished_at) WHERE data_pruned_at IS NULL AND finished_at IS NOT NULL;
CREATE INDEX executions_finished ON executions (finished_at) WHERE finished_at IS NOT NULL;
CREATE INDEX executions_retry_of ON executions (retry_of) WHERE retry_of IS NOT NULL;

-- Finished executions whose item payloads are due for pruning: saveData
-- none (all) or errorsOnly (all but failed) after p_grace, or older than
-- the tenant's data retention.
-- +goose StatementBegin
CREATE FUNCTION prunable_executions(p_grace interval, p_limit int)
RETURNS TABLE (tenant_id uuid, execution_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT e.tenant_id, e.id FROM executions e
    JOIN tenants t ON t.id = e.tenant_id
    JOIN workflow_versions v ON v.workflow_id = e.workflow_id AND v.id = e.version_id
    WHERE e.data_pruned_at IS NULL AND e.finished_at IS NOT NULL
      AND ((e.finished_at < now() - p_grace
            AND (v.definition -> 'settings' ->> 'saveData' = 'none'
                 OR (v.definition -> 'settings' ->> 'saveData' = 'errorsOnly' AND e.status <> 'failed')))
           OR (t.data_retention_days IS NOT NULL AND e.finished_at < now() - make_interval(days => t.data_retention_days)))
    ORDER BY e.finished_at
    LIMIT p_limit
$$;

-- Finished executions older than the tenant's execution retention. An
-- execution a retry still copies outputs from waits for that retry.
CREATE FUNCTION expired_executions(p_limit int)
RETURNS TABLE (tenant_id uuid, execution_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT e.tenant_id, e.id FROM executions e
    JOIN tenants t ON t.id = e.tenant_id
    WHERE t.execution_retention_days IS NOT NULL AND e.finished_at IS NOT NULL
      AND e.finished_at < now() - make_interval(days => t.execution_retention_days)
      AND NOT EXISTS (SELECT 1 FROM executions r WHERE r.retry_of = e.id)
    ORDER BY e.finished_at
    LIMIT p_limit
$$;
-- +goose StatementEnd
GRANT SELECT ON workflow_versions TO cocon_queue; -- tenants: since 00002
REVOKE ALL ON FUNCTION prunable_executions(interval, int), expired_executions(int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION prunable_executions(interval, int), expired_executions(int) TO cocon_app;
ALTER FUNCTION prunable_executions(interval, int) OWNER TO cocon_queue;
ALTER FUNCTION expired_executions(int) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION expired_executions(int);
DROP FUNCTION prunable_executions(interval, int);
REVOKE SELECT ON workflow_versions FROM cocon_queue;
DROP INDEX executions_retry_of;
DROP INDEX executions_finished;
DROP INDEX executions_unpruned;
ALTER TABLE executions DROP COLUMN data_pruned_at;
ALTER TABLE tenants DROP COLUMN execution_retention_days, DROP COLUMN data_retention_days;
