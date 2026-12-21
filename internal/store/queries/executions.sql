-- name: CreateWorkflow :exec
INSERT INTO workflows (id, tenant_id, project_id, name) VALUES ($1, $2, $3, $4);

-- name: InsertWorkflowVersion :exec
-- Content-addressed: saving identical content again is a no-op, except that
-- publishing content that so far existed only as a draft snapshot promotes
-- it to a published version (with the publisher's parent, author, message).
INSERT INTO workflow_versions (workflow_id, id, tenant_id, parent_id, kind, definition, message, author_id, content)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (workflow_id, id) DO UPDATE
SET kind = 'published', parent_id = excluded.parent_id, message = excluded.message, author_id = excluded.author_id
WHERE excluded.kind = 'published' AND workflow_versions.kind <> 'published';

-- name: GetWorkflowVersion :one
SELECT * FROM workflow_versions WHERE workflow_id = $1 AND id = $2;

-- name: InsertExecution :exec
INSERT INTO executions (id, tenant_id, workflow_id, version_id, mode, status, vars, traceparent, resume_token,
    parent_execution_id, parent_run_id, child_index, depth, state, state_version, trace_id)
VALUES ($1, $2, $3, $4, $5, 'running', $6, $7, $8,
    sqlc.narg('parent_execution_id'), sqlc.narg('parent_run_id'), sqlc.narg('child_index'), sqlc.arg('depth'),
    sqlc.arg('state'), sqlc.arg('state_version'), sqlc.narg('trace_id'));

-- name: GetExecution :one
SELECT * FROM executions WHERE id = $1;

-- name: LockExecution :one
-- Serializes all state changes of one execution (ENGINE.md §5.3).
SELECT id, tenant_id, workflow_id, version_id, status, cancel_requested_at
FROM executions WHERE id = $1 FOR UPDATE;

-- name: FinishExecution :exec
UPDATE executions SET status = $2, error = $3, finished_at = clock_timestamp()
WHERE id = $1 AND status IN ('running', 'waiting');

-- name: RequestCancel :execrows
UPDATE executions SET cancel_requested_at = clock_timestamp()
WHERE id = $1 AND status IN ('running', 'waiting') AND cancel_requested_at IS NULL;

-- name: CancelQueuedNodeRuns :exec
UPDATE node_runs SET status = 'cancelled', finished_at = clock_timestamp()
WHERE execution_id = $1 AND status IN ('queued', 'waiting');

-- name: InsertNodeRun :exec
INSERT INTO node_runs (id, tenant_id, execution_id, node_id, scope, iteration, status, idempotent, inputs, started_at, finished_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: InsertNodeRunOutput :exec
INSERT INTO node_run_outputs (node_run_id, port, tenant_id, item_count, size_bytes, items, schema, items_blob)
VALUES ($1, $2, $3, $4, $5, $6, $7, sqlc.narg('items_blob'));

-- name: GetNodeRun :one
SELECT * FROM node_runs WHERE id = $1;

-- name: GetNodeRunOutput :one
-- Follows output_source so retried executions reuse earlier outputs.
SELECT o.* FROM node_runs nr
JOIN node_run_outputs o ON (o.node_run_id = nr.id OR o.node_run_id = nr.output_source)
WHERE nr.execution_id = $1 AND nr.node_id = $2 AND nr.scope = $3 AND o.port = $4;

-- Outputs are joined with "= nr.id OR = nr.output_source", not with
-- coalesce(): under RLS, Postgres only uses join conditions it can prove
-- leakproof for index scans, and coalesce() is not, which made every query a
-- sequential scan of node_run_outputs. Copied runs (retries) have no outputs of
-- their own, so both forms match the same rows.
-- name: LoadRunStates :many
-- Everything the planner needs: status and output item counts per run.
SELECT nr.node_id, nr.scope, nr.status, nr.loop_done,
       coalesce(jsonb_object_agg(o.port, o.item_count) FILTER (WHERE o.port IS NOT NULL), '{}'::jsonb)::jsonb AS item_counts
FROM node_runs nr
LEFT JOIN node_run_outputs o ON (o.node_run_id = nr.id OR o.node_run_id = nr.output_source)
WHERE nr.execution_id = $1
GROUP BY nr.id;

-- name: CompleteNodeRun :execrows
-- Fenced: only the worker holding the current lease may complete the run.
UPDATE node_runs
SET status = $3, loop_done = $4, state = $5, error = $6, metrics = $7, state_writes = sqlc.narg('state_writes'), finished_at = clock_timestamp(),
    lease_token = NULL, lease_until = NULL
WHERE id = $1 AND lease_token = $2 AND status = 'running';

-- name: RetryNodeRun :execrows
UPDATE node_runs
SET status = 'queued', attempt = attempt + 1, available_at = $3,
    attempts_log = attempts_log || jsonb_build_array(sqlc.arg(attempt_error)::jsonb),
    lease_token = NULL, lease_until = NULL, worker_id = NULL
WHERE id = $1 AND lease_token = $2 AND status = 'running';

-- name: ExtendLease :one
UPDATE node_runs nr
SET lease_until = now() + make_interval(secs => sqlc.arg(lease_seconds)::float8)
WHERE nr.id = $1 AND nr.lease_token = $2 AND nr.status = 'running'
RETURNING (SELECT e.cancel_requested_at IS NOT NULL FROM executions e WHERE e.id = nr.execution_id)::boolean AS cancel_requested;

-- name: GetNodeRunByKey :one
SELECT * FROM node_runs WHERE execution_id = $1 AND node_id = $2 AND scope = $3;

-- name: EnsureWorkflow :exec
-- Creates the workflow unless it exists (cocon run uses stable IDs).
INSERT INTO workflows (id, tenant_id, project_id, name) VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO NOTHING;

-- name: ListNodeRuns :many
-- All runs of an execution in creation order, with their output item counts.
SELECT nr.node_id, nr.scope, nr.iteration, nr.status, nr.attempt, nr.crash_attempt, nr.error, nr.started_at, nr.finished_at,
       (nr.output_source IS NOT NULL)::boolean AS reused, nr.metrics,
       coalesce(jsonb_object_agg(o.port, o.item_count) FILTER (WHERE o.port IS NOT NULL), '{}'::jsonb)::jsonb AS item_counts
FROM node_runs nr
LEFT JOIN node_run_outputs o ON (o.node_run_id = nr.id OR o.node_run_id = nr.output_source)
WHERE nr.execution_id = $1
GROUP BY nr.id
ORDER BY nr.created_at, nr.id;

-- name: InsertRetryExecution :exec
INSERT INTO executions (id, tenant_id, workflow_id, version_id, mode, status, vars, retry_of, traceparent, resume_token,
    state, state_version)
VALUES ($1, $2, $3, $4, 'retry', 'running', $5, $6, $7, $8, sqlc.arg('state'), sqlc.arg('state_version'));

-- name: CopyNodeRuns :execrows
-- Carries completed runs of the given nodes into a retry execution. The
-- copies point at the original outputs (output_source) instead of copying
-- them (ENGINE.md §5.8).
INSERT INTO node_runs (id, tenant_id, execution_id, node_id, scope, iteration, status, idempotent, loop_done,
                       attempt, inputs, state, output_source, metrics, created_at, started_at, finished_at, state_writes)
SELECT gen_random_uuid(), nr.tenant_id, sqlc.arg('retry_id'), nr.node_id, nr.scope, nr.iteration, nr.status, nr.idempotent,
       nr.loop_done, nr.attempt, nr.inputs, nr.state, coalesce(nr.output_source, nr.id), nr.metrics, nr.created_at, nr.started_at, nr.finished_at,
       nr.state_writes
FROM node_runs nr
WHERE nr.execution_id = sqlc.arg('original_id')
  AND nr.status IN ('succeeded', 'skipped')
  AND nr.node_id = ANY(sqlc.arg('node_ids')::text[]);

-- name: NodeRunOutputSchemas :many
-- Inferred schema per port of one node run (following output_source).
SELECT o.port, o.schema
FROM node_runs nr
JOIN node_run_outputs o ON (o.node_run_id = nr.id OR o.node_run_id = nr.output_source)
WHERE nr.execution_id = $1 AND nr.node_id = $2 AND nr.scope = $3 AND o.schema IS NOT NULL
ORDER BY o.port;

-- name: LatestOutputSchemas :many
-- The newest inferred schema per node and port among the workflow's last
-- window executions (optionally of one version). Bounded: older executions
-- are not read, so nodes that only ran long ago have no schema here.
WITH recent AS (
    SELECT e.id, e.version_id FROM executions e
    WHERE e.workflow_id = sqlc.arg('workflow_id')
      AND (sqlc.narg('version_id')::text IS NULL OR e.version_id = sqlc.narg('version_id'))
    ORDER BY e.id DESC
    LIMIT sqlc.arg('window')
)
SELECT DISTINCT ON (nr.node_id, o.port)
       nr.node_id, o.port, o.schema, nr.execution_id, r.version_id, nr.finished_at
FROM recent r
JOIN node_runs nr ON nr.execution_id = r.id
JOIN node_run_outputs o ON (o.node_run_id = nr.id OR o.node_run_id = nr.output_source)
WHERE nr.status = 'succeeded' AND o.schema IS NOT NULL
ORDER BY nr.node_id, o.port, nr.finished_at DESC, nr.id DESC;

-- name: SuspendNodeRun :execrows
-- Fenced like CompleteNodeRun: the run waits until available_at. Without a
-- time only a resume wakes it: 9999-12-31 instead of 'infinity', which Go's
-- time.Time cannot hold.
UPDATE node_runs
SET status = 'waiting', available_at = coalesce(sqlc.narg('until')::timestamptz, '9999-12-31 00:00:00+00'::timestamptz),
    resumable = $3, resume = NULL, metrics = $4,
    lease_token = NULL, lease_until = NULL, worker_id = NULL
WHERE id = $1 AND lease_token = $2 AND status = 'running';

-- name: SetExecutionLiveStatus :exec
-- Switches a live execution between running and waiting.
UPDATE executions SET status = $2 WHERE id = $1 AND status IN ('running', 'waiting') AND status <> $2;

-- name: WakeDueNodeRuns :many
-- Wakes the execution's waits whose time has come (the execution is locked).
UPDATE node_runs
SET status = 'queued', available_at = now(),
    -- a run woken by its children keeps that reason (ADR 0024)
    resume = CASE WHEN resume ->> 'reason' = 'children' THEN resume
                  ELSE jsonb_build_object('reason', CASE WHEN resumable THEN 'timeout' ELSE 'timer' END, 'at', now()) END
WHERE execution_id = $1 AND status = 'waiting' AND available_at <= now()
RETURNING id;

-- name: WaitingRuns :many
SELECT id, node_id, scope, resumable FROM node_runs
WHERE execution_id = $1 AND status = 'waiting'
ORDER BY created_at, id;

-- name: ResumeNodeRun :execrows
UPDATE node_runs
SET status = 'queued', available_at = now(), resume = $2
WHERE id = $1 AND status = 'waiting' AND resumable;

-- name: ParentRunOf :one
SELECT parent_run_id FROM executions WHERE id = $1;

-- name: LockWaitingRun :one
-- Serializes siblings that finish at the same time (ADR 0024): each locks
-- the parent run row, then counts the live siblings in a new statement.
SELECT id FROM node_runs WHERE id = $1 AND status = 'waiting' FOR UPDATE;

-- name: WakeParentRun :execrows
-- The parent run becomes due once no child is live; the scheduler wakes it.
UPDATE node_runs nr SET available_at = now(), resume = jsonb_build_object('reason', 'children', 'at', now())
WHERE nr.id = sqlc.arg('id') AND nr.status = 'waiting'
  AND NOT EXISTS (SELECT 1 FROM executions c WHERE c.parent_run_id = sqlc.arg('id') AND c.status IN ('running', 'waiting'));

-- name: ChildExecutions :many
SELECT id, status, error FROM executions WHERE parent_run_id = $1 ORDER BY child_index;

-- name: LiveChildren :many
SELECT id FROM executions WHERE parent_execution_id = $1 AND status IN ('running', 'waiting');

-- name: UnwakeRun :exec
-- Undoes a wake-up made while siblings were still being inserted.
UPDATE node_runs SET available_at = '9999-12-31 00:00:00+00'::timestamptz, resume = NULL
WHERE id = $1 AND status = 'waiting';
