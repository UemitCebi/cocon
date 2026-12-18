-- +goose Up
-- Approval policies can gate agent actions (ADR 0045, step 1), optionally
-- only for some node types (empty: every node type).
ALTER TABLE approval_policies DROP CONSTRAINT approval_policies_action_check;
ALTER TABLE approval_policies ADD CONSTRAINT approval_policies_action_check CHECK (action IN ('publish', 'run', 'deploy', 'act'));
ALTER TABLE approval_policies ADD COLUMN node_types text[] NOT NULL DEFAULT '{}';
ALTER TABLE approval_policies ADD CONSTRAINT approval_policies_node_types_act CHECK (action = 'act' OR cardinality(node_types) = 0);
ALTER TABLE approvals DROP CONSTRAINT approvals_action_check;
ALTER TABLE approvals ADD CONSTRAINT approvals_action_check CHECK (action IN ('publish', 'run', 'deploy', 'act'));

-- +goose Down
DELETE FROM approvals WHERE action = 'act';
ALTER TABLE approvals DROP CONSTRAINT approvals_action_check;
ALTER TABLE approvals ADD CONSTRAINT approvals_action_check CHECK (action IN ('publish', 'run', 'deploy'));
DELETE FROM approval_policies WHERE action = 'act';
ALTER TABLE approval_policies DROP CONSTRAINT approval_policies_node_types_act;
ALTER TABLE approval_policies DROP COLUMN node_types;
ALTER TABLE approval_policies DROP CONSTRAINT approval_policies_action_check;
ALTER TABLE approval_policies ADD CONSTRAINT approval_policies_action_check CHECK (action IN ('publish', 'run', 'deploy'));
