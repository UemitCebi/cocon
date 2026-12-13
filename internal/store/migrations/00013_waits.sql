-- +goose Up
-- Durable waits (ADR 0023): a node run can suspend (status waiting) until a
-- time (available_at) or a resume request; an execution whose only
-- unfinished runs are waiting has status waiting.
ALTER TABLE executions DROP CONSTRAINT executions_status_check;
ALTER TABLE executions ADD CONSTRAINT executions_status_check
    CHECK (status IN ('running', 'waiting', 'succeeded', 'failed', 'cancelled'));
-- Capability for the public resume URL; one per execution.
ALTER TABLE executions ADD COLUMN resume_token text NULL;

ALTER TABLE node_runs DROP CONSTRAINT node_runs_status_check;
ALTER TABLE node_runs ADD CONSTRAINT node_runs_status_check
    CHECK (status IN ('queued', 'running', 'waiting', 'succeeded', 'skipped', 'failed', 'interrupted', 'cancelled'));
-- resumable: a resume request may wake the run (otherwise only its time).
-- resume: why the run was woken ({"reason": "timer"|"resumed"|"timeout", …}).
ALTER TABLE node_runs ADD COLUMN resumable boolean NOT NULL DEFAULT false,
                      ADD COLUMN resume jsonb NULL;
CREATE INDEX node_runs_waiting ON node_runs (available_at) WHERE status = 'waiting';

-- Executions with waits due now, across tenants, without locking: each is
-- then woken in a tenant transaction that locks the execution first (the
-- same lock order as commits and cancellation).
-- +goose StatementBegin
CREATE FUNCTION due_waits(p_limit int)
RETURNS TABLE (tenant_id uuid, execution_id uuid)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT DISTINCT d.tenant_id, d.execution_id FROM (
        SELECT q.tenant_id, q.execution_id FROM node_runs q
        WHERE q.status = 'waiting' AND q.available_at <= now()
        ORDER BY q.available_at
        LIMIT p_limit
    ) d
$$;
-- +goose StatementEnd

-- Resolves a public resume URL: the tenant of the execution if the token
-- matches, otherwise nothing.
-- +goose StatementBegin
CREATE FUNCTION resume_tenant(p_execution uuid, p_token text)
RETURNS uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public AS $$
    SELECT e.tenant_id FROM executions e
    WHERE e.id = p_execution AND e.resume_token IS NOT NULL AND e.resume_token = p_token
$$;
-- +goose StatementEnd

GRANT SELECT ON executions TO cocon_queue;
REVOKE ALL ON FUNCTION due_waits(int), resume_tenant(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION due_waits(int), resume_tenant(uuid, text) TO cocon_app;
ALTER FUNCTION due_waits(int) OWNER TO cocon_queue;
ALTER FUNCTION resume_tenant(uuid, text) OWNER TO cocon_queue;

-- +goose Down
DROP FUNCTION resume_tenant(uuid, text);
DROP FUNCTION due_waits(int);
REVOKE SELECT ON executions FROM cocon_queue;
DROP INDEX node_runs_waiting;
ALTER TABLE node_runs DROP COLUMN resume, DROP COLUMN resumable;
ALTER TABLE node_runs DROP CONSTRAINT node_runs_status_check;
ALTER TABLE node_runs ADD CONSTRAINT node_runs_status_check
    CHECK (status IN ('queued', 'running', 'succeeded', 'skipped', 'failed', 'interrupted', 'cancelled'));
ALTER TABLE executions DROP COLUMN resume_token;
ALTER TABLE executions DROP CONSTRAINT executions_status_check;
ALTER TABLE executions ADD CONSTRAINT executions_status_check
    CHECK (status IN ('running', 'succeeded', 'failed', 'cancelled'));
