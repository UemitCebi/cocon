-- name: CreateWorkflowWithDraft :one
INSERT INTO workflows (id, tenant_id, project_id, name, draft, draft_revision, draft_updated_at, draft_updated_by, created_by)
VALUES ($1, $2, $3, $4, $5, 1, now(), sqlc.narg('author'), sqlc.narg('author'))
RETURNING *;

-- name: GetWorkflow :one
SELECT * FROM workflows WHERE id = $1;

-- name: GetWorkflowForUpdate :one
SELECT * FROM workflows WHERE id = $1 FOR UPDATE;

-- name: ListWorkflows :many
SELECT id, tenant_id, project_id, name, published_version_id, active, draft_revision, draft_updated_at, created_at, updated_at, key, task,
    regressed_at, regressed_execution_id, regressed_failures
FROM workflows WHERE project_id = $1 AND test_of IS NULL ORDER BY name, id;

-- name: UpdateDraft :execrows
-- Optimistic concurrency: only applies when base_revision is current.
UPDATE workflows
SET draft = $2, name = $3, draft_revision = draft_revision + 1,
    draft_updated_at = now(), draft_updated_by = sqlc.narg('author'), updated_at = now()
WHERE id = $1 AND draft_revision = sqlc.arg('base_revision');

-- name: SetPublishedVersion :exec
-- Another version starts without a regression flag (ADR 0045 step 4).
UPDATE workflows SET published_version_id = $2, updated_at = now(),
    regressed_at = NULL, regressed_execution_id = NULL, regressed_failures = 0, regression_since = now()
WHERE id = $1;

-- name: InsertPublication :exec
INSERT INTO workflow_publications (id, tenant_id, workflow_id, version_id, action, actor_id)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: ListVersions :many
SELECT workflow_id, id, kind, parent_id, author_id, message, created_at
FROM workflow_versions WHERE workflow_id = $1
ORDER BY created_at DESC, id;

-- name: ListPublications :many
SELECT * FROM workflow_publications WHERE workflow_id = $1 ORDER BY created_at DESC, id;

-- name: ListExecutions :many
SELECT id, workflow_id, version_id, mode, status, retry_of, error, created_at, finished_at
FROM executions
WHERE workflow_id = $1
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
  AND (sqlc.narg('before')::uuid IS NULL OR id < sqlc.narg('before'))
ORDER BY id DESC
LIMIT sqlc.arg('max_rows');

-- name: ProjectWorkflowsForDeploy :many
-- Every workflow of a project with its draft (deploy plans and exports, ADR 0027).
SELECT * FROM workflows WHERE project_id = $1 AND test_of IS NULL ORDER BY key NULLS LAST, name, id;

-- name: LockProjectWorkflows :many
-- Locks the project's keyed workflows for applying a deploy, in id order.
SELECT * FROM workflows WHERE project_id = $1 AND key IS NOT NULL ORDER BY id FOR UPDATE;

-- name: CreateKeyedWorkflow :exec
INSERT INTO workflows (id, tenant_id, project_id, name, key, draft, draft_revision, draft_updated_at, draft_updated_by, created_by)
VALUES ($1, $2, $3, $4, $5, $6, 1, now(), sqlc.narg('author'), sqlc.narg('author'));

-- name: SetWorkflowKey :execrows
UPDATE workflows SET key = $2, updated_at = now() WHERE id = $1;

-- name: EnsureScratchWorkflow :one
-- A hidden workflow: the one test runs of a key execute in (ADR 0028), or
-- the one of a project's agent actions (ADR 0045).
INSERT INTO workflows (id, tenant_id, project_id, name, test_of)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (project_id, test_of) WHERE test_of IS NOT NULL DO UPDATE SET updated_at = now()
RETURNING id;

-- name: UnlinkTask :exec
-- Takes the task from the project's other workflow that has it.
UPDATE workflows w SET task = NULL, regressed_at = NULL, regressed_execution_id = NULL, regressed_failures = 0
FROM workflows me
WHERE me.id = $1 AND w.project_id = me.project_id AND w.id <> me.id AND w.task = sqlc.arg('task')::text;

-- name: LinkTask :exec
-- A flag belongs to the task the workflow had.
UPDATE workflows SET task = sqlc.narg('task'), regressed_at = NULL, regressed_execution_id = NULL, regressed_failures = 0
WHERE id = $1 AND task IS DISTINCT FROM sqlc.narg('task');

-- name: TaskWorkflow :one
SELECT * FROM workflows WHERE project_id = $1 AND task = sqlc.arg('task')::text AND published_version_id IS NOT NULL;
