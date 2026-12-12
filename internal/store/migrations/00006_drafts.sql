-- +goose Up
-- Drafts, authorship and publish history (ADR 0009, SPEC §5.3).
-- Each workflow keeps one editable draft (any definition that parses, even if
-- it does not compile yet) with a revision counter for optimistic concurrency.
ALTER TABLE workflows
    ADD COLUMN draft            jsonb       NULL,
    ADD COLUMN draft_revision   int         NOT NULL DEFAULT 0,
    ADD COLUMN draft_updated_at timestamptz NULL,
    ADD COLUMN draft_updated_by uuid        NULL,
    ADD COLUMN created_by       uuid        NULL;

ALTER TABLE workflow_versions ADD COLUMN author_id uuid NULL;

-- Every move of the published pointer: publish (new or existing version)
-- and rollback. Append-only.
CREATE TABLE workflow_publications (
    id          uuid PRIMARY KEY,
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    workflow_id uuid NOT NULL,
    version_id  text NOT NULL,
    action      text NOT NULL CHECK (action IN ('publish', 'rollback')),
    actor_id    uuid NULL,
    created_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (workflow_id, version_id) REFERENCES workflow_versions (workflow_id, id) ON DELETE CASCADE
);
CREATE INDEX workflow_publications_workflow ON workflow_publications (tenant_id, workflow_id, created_at DESC);
ALTER TABLE workflow_publications ENABLE ROW LEVEL SECURITY;
ALTER TABLE workflow_publications FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON workflow_publications
    USING (tenant_id = app_current_tenant()) WITH CHECK (tenant_id = app_current_tenant());

-- Execution listings page by ID (UUIDv7, time-ordered).
CREATE INDEX executions_workflow_id ON executions (tenant_id, workflow_id, id DESC);

-- +goose Down
DROP INDEX executions_workflow_id;
DROP TABLE workflow_publications;
ALTER TABLE workflow_versions DROP COLUMN author_id;
ALTER TABLE workflows
    DROP COLUMN draft, DROP COLUMN draft_revision, DROP COLUMN draft_updated_at,
    DROP COLUMN draft_updated_by, DROP COLUMN created_by;
