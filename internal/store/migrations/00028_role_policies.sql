-- +goose Up
-- Cross-tenant function owners use role policies instead of BYPASSRLS
-- (ADR 0047). cocon_queue and cocon_auth own the SECURITY DEFINER functions
-- that work across tenants or before a tenant context exists. They get one
-- permissive policy per table and command, mirroring exactly the table
-- privileges granted to them in earlier migrations. Each policy also requires
-- current_user to be the role itself, which holds only inside its SECURITY
-- DEFINER functions: members that inherit the role (cocon_owner, which must
-- inherit it to replace those functions in migrations) gain nothing. The tenant_isolation
-- policies are unchanged; for these roles app_current_tenant() is NULL, so
-- those add nothing. Tables without a policy for them stay invisible to them
-- (TestRolePolicies keeps grants and policies in step).
--
-- Installations created before this migration still have BYPASSRLS on both
-- roles; both states work. Drop it once as a superuser (deployment guide):
--   ALTER ROLE cocon_queue NOBYPASSRLS; ALTER ROLE cocon_auth NOBYPASSRLS;

CREATE POLICY cocon_auth_select ON api_tokens FOR SELECT TO cocon_auth USING (current_user = 'cocon_auth');
CREATE POLICY cocon_auth_select ON users FOR SELECT TO cocon_auth USING (current_user = 'cocon_auth');
CREATE POLICY cocon_queue_select ON agent_traces FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_update ON agent_traces FOR UPDATE TO cocon_queue USING (current_user = 'cocon_queue') WITH CHECK (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON approvals FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_update ON approvals FOR UPDATE TO cocon_queue USING (current_user = 'cocon_queue') WITH CHECK (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_delete ON approvals FOR DELETE TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON audit_events FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_delete ON audit_events FOR DELETE TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON blob_refs FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON blobs FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON error_triggers FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON executions FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON node_runs FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_update ON node_runs FOR UPDATE TO cocon_queue USING (current_user = 'cocon_queue') WITH CHECK (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON schedules FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON webhook_deliveries FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_delete ON webhook_deliveries FOR DELETE TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON webhooks FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON workflow_seen_keys FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_delete ON workflow_seen_keys FOR DELETE TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON workflow_versions FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');
CREATE POLICY cocon_queue_select ON workflows FOR SELECT TO cocon_queue USING (current_user = 'cocon_queue');

-- +goose Down
DROP POLICY cocon_auth_select ON api_tokens;
DROP POLICY cocon_auth_select ON users;
DROP POLICY cocon_queue_select ON agent_traces;
DROP POLICY cocon_queue_update ON agent_traces;
DROP POLICY cocon_queue_select ON approvals;
DROP POLICY cocon_queue_update ON approvals;
DROP POLICY cocon_queue_delete ON approvals;
DROP POLICY cocon_queue_select ON audit_events;
DROP POLICY cocon_queue_delete ON audit_events;
DROP POLICY cocon_queue_select ON blob_refs;
DROP POLICY cocon_queue_select ON blobs;
DROP POLICY cocon_queue_select ON error_triggers;
DROP POLICY cocon_queue_select ON executions;
DROP POLICY cocon_queue_select ON node_runs;
DROP POLICY cocon_queue_update ON node_runs;
DROP POLICY cocon_queue_select ON schedules;
DROP POLICY cocon_queue_select ON webhook_deliveries;
DROP POLICY cocon_queue_delete ON webhook_deliveries;
DROP POLICY cocon_queue_select ON webhooks;
DROP POLICY cocon_queue_select ON workflow_seen_keys;
DROP POLICY cocon_queue_delete ON workflow_seen_keys;
DROP POLICY cocon_queue_select ON workflow_versions;
DROP POLICY cocon_queue_select ON workflows;
