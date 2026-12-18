---
title: store module
status: current
summary: Postgres access — tenant-scoped transactions with RLS, migrations, workflows/versions, executions, the node run queue and workflow state.
related_code:
  - internal/store
  - deploy/postgres/init
  - sqlc.yaml
---

# store

## Responsibility

All database access. Owns the connection pool, the tenant-scoped transaction
helper that makes row-level security work ([ADR 0004](../../decisions/0004-multi-tenancy-rls.md)),
the embedded goose migrations and the sqlc-generated query layer. It does
**not** contain business rules; callers (API, engine) decide what to query.

## Key files

Package `cocon.xebi.io/internal/store`; generated queries in `…/internal/store/sqlcgen`.


- `store.go` — `Open`, `Store.InTenant` (sets `app.tenant_id` in the `BEGIN` statement itself, so a tenant transaction costs no extra round trip), `Store.Admin` (no tenant, for installation-level tables), `CheckSchema` (fails with `ErrSchemaOutdated` when a required function or column is missing; update `requiredFunctions` / `requiredColumns` with each migration), `UnprotectedTenantTables` (tables with `tenant_id` lacking forced RLS; a test requires it to be empty).
- `auth.go` — `AuthenticateToken` (calls `authenticate_token`, hand-written like the queue functions).
- `workflows.go` — `CreateWorkflow`, `SaveVersion` (content-addressed, idempotent; stores the hashed `content` bytes verbatim next to the `definition` jsonb), `LoadDefinition` (executable part from `content`, name and `ui` from `definition`; legacy rows without `content` from `definition`; never recomputes the id), `SetTenantCap`, read helpers.
- `drafts.go` — `CreateWorkflowDraft`, `Workflow`, `Workflows`, `SaveDraft` (revision check, `ErrRevisionConflict`), `Publish` (locks the workflow, checks the compiled revision, no-op when already live), `Rollback` (only to `published` versions, `ErrNotPublished`); both take the new live version's `trigger.Set` and sync it when the workflow is active, `Versions`, `Version`, `Publications`, `Executions` (cursor by ID), `NodeRunByKey`, `ErrNotFound`.
- `triggers.go` — activation and webhooks ([ADR 0023](../../decisions/0023-triggers-and-durable-waits.md)): `SetActive` (needs a published version, `ErrNotPublishedYet`; deactivating keeps the webhook rows inactive so generated paths survive), `syncTriggers` (upserts webhook rows, deletes those of removed nodes; a route held by another active workflow is `ErrTriggerConflict`), `Webhooks`, `ResolveWebhook` (calls `resolve_webhook`), `PurgeDeliveries`, `WebhookOutcome` (status and stored response), `LastMainOutput`, `TenantSlug`, `DuplicateError`, and `ExecutionEvents` (a `LISTEN cocon_execution_events` hub: `Run`, `Subscribe(executionID)`).
- `errortriggers.go` — error workflows ([ADR 0024](../../decisions/0024-workflow-plumbing.md)): finishing an execution as `failed` queues an `error_triggers` row in the same transaction if its version's `settings.errorWorkflow` holds a workflow ID and its mode is neither `error` nor `test` (`QueueErrorTrigger`). `DueErrorTriggers` (calls `due_error_triggers`), `FireErrorTrigger` (claims one row with `FOR UPDATE SKIP LOCKED`, checks that the error workflow exists in the same project and is published, builds the `FailedExecution` (error from the execution, else from the last failed node) and starts the execution through the caller's `build` callback; a reason it cannot start is recorded on the row and returned as `ErrErrorWorkflow`, never retried), `ErrorTriggerOf` (outcome for the API).
- `subworkflows.go` — sub-workflows ([ADR 0024](../../decisions/0024-workflow-plumbing.md)): `Result.Children` (`StartParams` with `Depth` and `Parent{ExecutionID, RunID, Index}`) are started by `CompleteNodeRun` in the same transaction as the run's completion or suspension (`startChildren`; afterwards the parent run's wake-up is decided again, because a child that finishes while starting would otherwise wake it before its siblings exist). Finishing a child calls `wakeParent`: it locks the waiting parent **run** row (never the parent execution), then, in a new statement, makes it due with `resume.reason = children` once no sibling is live; `WakeDueNodeRuns` keeps that reason. `ChildResults` (status, last main output, error per child in start order), `LiveChildren` (for cancelling).
- `blobs.go` — binary data ([ADR 0024](../../decisions/0024-workflow-plumbing.md)): `SetBlobs(backend)` (a `blob.Backend`, directory or S3; nil: disabled, `ErrNoBlobStore` wraps `sdk.ErrUnsupported`), `PutBlob` (stages the data, then upserts the `blobs` row and commits the data to the backend in one transaction, so garbage collection — which deletes the row and the file or object in its own transaction — never races a writer), `OpenBlob` (only the tenant's blobs), `ExecutionBlob` (only blobs the execution references), `CheckBlobs` (`ErrUnknownBlob`), `CollectBlobs(age, limit)` (unreferenced blobs older than `BlobGrace` = 48 h). `StartParams.BlobIDs` and `Result.BlobIDs` are recorded as `blob_refs` with the trigger output and node outputs; `PruneData` deletes an execution's refs.
- `offload.go` — large outputs ([ADR 0024](../../decisions/0024-workflow-plumbing.md)): `SetOffloadThreshold(n)` (needs `SetBlobs`); `CompleteNodeRun` (node outputs and children's trigger outputs) and `StartExecution` store outputs above it as a blob before their transaction (`Output.Blob`, `items_blob`, `items` NULL; the blob joins the execution's refs). `LoadOutputItems`, `LastMainOutput` and `ChildResults` read offloaded items back (`outputItems`); pruning clears `items_blob` too.
- `retention.go` — saveData and tenant retention ([ADR 0024](../../decisions/0024-workflow-plumbing.md)): `PruneData(grace, limit)` lists candidates with `prunable_executions` (saveData `none`, or `errorsOnly` and not failed, after the grace period `PruneGrace` = 1 h; or older than the tenant's `data_retention_days`) and, per tenant under RLS, nulls `node_run_outputs.items`, clears node run `state`/`resume`, deletes webhook answers and sets `executions.data_pruned_at`. `DeleteExpired(limit)` deletes executions older than `execution_retention_days` (`expired_executions`; never one a retry still references). `Tenant`, `SetRetention` (`Retention{DataDays, ExecutionDays, AuditDays}`, nil = forever). `RetryExecution` refuses pruned executions (`ErrDataPruned`).
- `schedules.go` — `Schedules` (registrations with next and last run), `DueSchedules` (calls `due_schedules`), `FireSchedule` (claims one due schedule with `FOR UPDATE SKIP LOCKED` in a tenant transaction, applies the overlap policy, starts the execution through the caller's `build` callback and moves `next_run_at` with `trigger.Spec.After`, all in that transaction; a `build` error skips the run time instead of retrying it every tick). `syncTriggers` also upserts schedules (keeping `next_run_at` while spec and time zone are unchanged) and `SetActive(false)` deletes them. `StartExecution` and `FireSchedule` share `startExecution`, which runs inside a given transaction.
- `waits.go` — durable waits ([ADR 0023](../../decisions/0023-triggers-and-durable-waits.md)): `DueWaits` (calls `due_waits`), `WakeDue` (locks the execution, requeues its due waits with `resume = {reason: timer|timeout}`, marks it running), `ResumeTenant` (calls `resume_tenant` for public resume URLs), `Resume` (`ResumeRequest`: wakes a resumable wait of a node with `resume = {reason: resumed, data, by, at}`; `ErrNotWaiting`, `ErrAmbiguousResume`). `CompleteNodeRun` with `Result.Wait` suspends the run instead (`SuspendNodeRun`, fenced; no time = 9999-12-31, because Go's `time.Time` cannot hold `infinity`). `replan` keeps the execution status in step: `waiting` when only waiting runs are unfinished, `running` otherwise (`setLiveStatus`); `Live(status)` is true for both. Cancelling also cancels waiting runs. A run that asks to wait after a cancel was requested (the cancel arrived while it ran) is cancelled instead, and its sub-workflow children are not started. Every execution gets a random `resume_token` (`ResumeToken()`), retries a new one.
- `local.go` — `EnsureTenant`, `EnsureProject`, `EnsureWorkflow` (used by `cocon run`), `NodeRuns` (per-run summary with item counts).
- `executions.go` — execution lifecycle and queue: `StartExecution` (with `StartParams.DedupKey`: a repeated key returns `*DuplicateError` and writes nothing), `ClaimNodeRuns` (optional tenant filter), `Heartbeat`, `CompleteNodeRun` (stores `Result.Response` in `execution_responses`, first one wins), `RetryNodeRun`, `SweepExpired`, `CancelExecution`, `Replan`, `RetryExecution` (new `retry` execution; copies kept succeeded/skipped runs with `output_source = coalesce(orig.output_source, orig.id)`, then replans; `ErrExecutionRunning` while the original runs).
- `worker.go` — what a worker needs per claim: `LoadRunContext` (run, execution, input refs, previous loop iteration's state), `LoadOutputItems` (follows `output_source`), `RunInputs` (another run's input refs by node and scope, for `nodes["<id>"]`), `ListenNodeRuns` (reconnecting `LISTEN cocon_node_runs`, coalesced wake-ups); `listen` (one dedicated connection per channel, calls back with `""` after connecting) is shared with `ExecutionEvents`.
- `storetest/` — test helpers: `Setup` starts Postgres 18 in a container, creates the roles, migrates as `cocon_owner` and connects as `cocon_app` (`SetupURL` also returns its URL, for tests that start cocon processes); `Tenant`, `Project`, `WithUser`.
- Migration `00007_observability.sql` — `node_runs.metrics` (per-run measurements, `Result.Metrics` / `RunMetrics`: items in/out, output bytes, duration, and `inputTokens`/`outputTokens` of metered services when recorded, shown in `NodeRunSummary.Metrics` and kept by retries) and `queue_stats()` (`SECURITY DEFINER`, owned by `cocon_queue`; counts per tenant across RLS for `Store.QueueStats`, the metrics endpoint).
- Migration `00008_traceparent.sql` — `executions.traceparent` (W3C trace context of the starting span; `StartParams.Traceparent`, `RetryParams.Traceparent`).
- Migration `00009_output_schemas.sql` — `node_run_outputs.schema` (inferred JSON Schema per output, `Output.Schema`); `LatestSchemas` (newest per node and port over the workflow's last `SchemaWindow` = 50 executions, optionally one version) and `OutputSchemas` (per node run) in `drafts.go`.
- Migration `00010_version_content.sql` — `workflow_versions.content`: the canonical bytes the version id hashes ([ADR 0022](../../decisions/0022-one-way-doors.md)); NULL for older versions. `TestVersionContent` covers storing, reloading without rehashing and legacy rows.
- Migration `00011_webhooks.sql` — `workflows.active`; `webhooks` (one row per webhook node: method, effective `path`, kept `generated_path`, `active`; unique route per tenant among active rows); `webhook_deliveries` (dedup keys, purged after 24 h); `execution_responses`; all with forced RLS. Triggers notify `cocon_execution_events` with the execution id when a response is stored or an execution finishes. `resolve_webhook` and `purge_webhook_deliveries` are `SECURITY DEFINER` functions owned by `cocon_queue`.
- Migration `00012_schedules.sql` — `schedules` (spec, time zone, overlap, `next_run_at`, last execution; forced RLS) and `due_schedules(limit)` (`SECURITY DEFINER`, owned by `cocon_queue`, lists without locking).
- Migration `00018_output_offload.sql` — `node_run_outputs.items_blob`.
- Migration `00019_workflow_keys.sql` — `workflows.key` (nullable, pattern-checked, unique per project; [ADR 0027](../../decisions/0027-workflows-as-code.md)).
- Migration `00020_test_runs.sql` — `workflows.test_of`: the key whose test runs a hidden scratch workflow holds (unique per project, never together with `key`), and execution mode `test` ([ADR 0028](../../decisions/0028-test-fixtures.md)). Workflow listings and `ProjectWorkflowsForDeploy` skip scratch workflows; `QueueErrorTrigger` skips modes `error` and `test`. `Store.ScratchWorkflow` (`local.go`) gets or creates the scratch workflow of a key (`EnsureScratchWorkflow`, an upsert).
- Migration `00021_agent_tokens.sql` — token kind `agent`; `api_tokens.project_id` (FK to the project, cascade), `capabilities` (subset of invoke, diagnose, author) and `workflows` (invoke list), with a check that exactly agent tokens have a project and capabilities; `authenticate_token` also returns them (`TokenOwner.ProjectID`, `Capabilities`, `Workflows`). Queries `InsertAgentToken`, `ListAgentTokens`, `RevokeAgentToken`, `ProjectWorkflowIDs`.
- Migration `00022_audit_log.sql` ([ADR 0030](../../decisions/0030-audit-log.md), module [audit](audit.md)):
  - `audit_events` with forced RLS, and indexes by tenant, by project and by `created_at`.
  - `cocon_app` loses UPDATE and DELETE and may update only the outcome columns.
  - The trigger `audit_events_guard` refuses any change to a finished row and any change to a project once it is set. Only `cocon_queue` may delete.
  - `tenants.audit_retention_days` defaults to 365.
  - `prune_audit_events(limit)` is `SECURITY DEFINER`, owned by `cocon_queue`, and deletes in batches.
- Migration `00023_approvals.sql` ([ADR 0031](../../decisions/0031-approval-policies.md), module [approvals](approvals.md)):
  - `approval_policies`: one per project and action, with workflows, `expires_after` in seconds, and `notify_workflow_id`.
  - `approvals`: the stored request until the decision, pin, summary, status, decision and result. Check constraints tie `decided_at` to the status and clear the request once decided.
  - Both tables have forced RLS.
  - Execution mode `approval`, and audit `via` `approval`.
  - `prune_approvals(limit)` is `SECURITY DEFINER`, owned by `cocon_queue`. It marks expired requests and deletes decided ones older than the audit retention.
- `traces.go` and migration `00026_agent_actions.sql`: agent actions ([ADR 0045](../../decisions/0045-crystallization.md)). `api_tokens.act_types` and `act_credentials` (only on agent tokens; `authenticate_token` and `ActiveTokenOwner` return them), capability `act`, execution mode `agent`. Table `agent_traces` (forced RLS): task, token, status `open | succeeded | failed | abandoned`, note, call count, last call. `executions.trace_id` links a call to its trace. `StartParams.Trace` (`TraceCall`) creates the trace or counts the call in the transaction that starts the execution; an open trace takes calls only from its token, for its task, and within 24 hours of the last call (`ErrTraceClosed`). `ActionWorkflow` gets or creates the project's hidden action workflow (`test_of` = `ActionWorkflowKey`, `*agent-actions`). `Trace`, `EndTrace`, `AbandonTraces` (`abandon_traces(limit)`, `SECURITY DEFINER`, owned by `cocon_queue`, run hourly by retention: traces without a call for 24 hours become `abandoned`).
- Migration `00027_act_approvals.sql`: approval action `act` and `approval_policies.node_types` (only on `act` policies; `UpsertApprovalPolicy` writes it, `ApprovalPolicy.NodeTypes`, `CoversType`).
- `state.go`: workflow state ([ADR 0032](../../decisions/0032-sync-primitives.md)). `startExecution` and `RetryExecution` store the snapshot (`executions.state`, `state_version`; test executions take `StartParams.State`); `CompleteNodeRun` stores `Result.StateWrites`; on `planner.Finish` with success `commitState` merges the succeeded runs' writes in finish order onto the snapshot and saves it by compare-and-set on the version (insert for version 0). No match: the execution finishes `failed` with `state_conflict`; over the limits `state_too_large`; test executions only record the result. The saved state is recorded as `executions.state_after`. `WorkflowState`, `PutWorkflowState` (a person; `IsStateInvalid`). Migration `00024_workflow_state.sql` (table `workflow_state` with forced RLS, the execution and node run columns); `CopyNodeRuns` copies `state_writes` for retries. Seen keys ([ADR 0040](../../decisions/0040-deduplication.md)): `commitState` splits `$seen` from the writes (`wfstate.SplitWrites`), saves state only when there are state changes, and inserts the merged keys (`InsertSeenKeys`, later expiry wins) unless the execution is a test; `SeenKeys` (hex hashes, not expired), `PruneSeenKeys`. Migration `00025_seen_keys.sql`: `workflow_seen_keys` (forced RLS) and `prune_seen_keys(limit)` (`SECURITY DEFINER`, owned by `cocon_queue`).
- `approvals.go`: policies, approvals (`DecideApproval` locks the pending row and returns it with its request), `PruneApprovals`, `ActiveTokenOwner` (a token's owner by ID, under the conditions of `authenticate_token`), `ProjectHasWorkflows`.
- `audit.go`:
  - `BeginEvent` and `EndEvent` implement `audit.Recorder`. `EndEvent` fails with `ErrNotFound` when the event is already finished.
  - `AuditEvents(tenant, AuditFilter)` lists newest first; `Before` is the cursor.
  - `PruneAudit`.
  - `TestAuditLog` covers the store side.
- `deploy.go`:
  - `DeployState` returns the project's workflows with parsed drafts, and its credentials by name.
  - `ApplyDeploy` locks the project's keyed workflows in id order, then applies every `DeployStep` in one transaction:
    - create the workflow with its key;
    - replace the draft;
    - insert the published version and move the pointer;
    - switch activation, or sync triggers when an active workflow is republished.
    - Any step whose workflow no longer matches the plan (revision, live version, key), or a key taken in the meantime, aborts everything with `ErrDeployConflict`.
  - `SetWorkflowKey` (`ErrKeyTaken`).
- Migration `00017_blobs.sql` — `blobs` (tenant, content ID, size, media type) and `blob_refs` (execution → blob, FK on tenant and blob), both with RLS; `unreferenced_blobs(age, limit)` (`SECURITY DEFINER`, list only).
- Migration `00016_retention.sql` — `tenants.data_retention_days` (default 30) and `execution_retention_days` (default 90), `executions.data_pruned_at`, indexes for unpruned, finished and retried executions; `prunable_executions(grace, limit)` and `expired_executions(limit)` (`SECURITY DEFINER`, list only).
- Migration `00015_subworkflows.sql` — `executions.parent_execution_id`, `parent_run_id`, `child_index`, `depth`, with indexes for children by run and by execution.
- Migration `00014_error_workflows.sql` — execution mode `error`; `error_triggers` outbox (RLS); `due_error_triggers(limit)` (`SECURITY DEFINER`, owned by `cocon_queue`).
- Migration `00013_waits.sql` — status `waiting` for executions and node runs, `executions.resume_token`, `node_runs.resumable` and `.resume`, index on waiting runs by `available_at`; `due_waits(limit)` and `resume_tenant(execution, token)` (`SECURITY DEFINER`, owned by `cocon_queue`).
- `migrate.go` — `Migrator` over embedded `migrations/*.sql` (goose provider API).
- Migration `00003_credentials.sql` — `tenant_keys` (one per tenant, wrapped by the master key) and `credentials` (sealed data, unique name per project), both with forced RLS ([ADR 0018](../../decisions/0018-credentials-and-outbound-http.md)).
- Migration `00006_drafts.sql` — workflow drafts (`draft`, `draft_revision`, `draft_updated_*`, `created_by`), `workflow_versions.author_id`, `workflow_publications` (append-only publish/rollback history, forced RLS), index for execution listings. `InsertWorkflowVersion` promotes an existing `draft_snapshot` to `published` when the same content is published.
- Migration `00005_auth.sql` — `users` (per tenant, unique lower-case email), `api_tokens` (SHA-256 hashes, kind, expiry, revocation), `project_members`, all with forced RLS; `authenticate_token(bytea)` owned by `cocon_auth` ([ADR 0019](../../decisions/0019-authentication-and-authorization.md)). Fails early with instructions if the role is missing.
- `queries/auth.sql` — users, tokens, memberships, projects by member.
- Migration `00004_claim_tenant_filter.sql` — `claim_node_runs` gains `p_tenant uuid` (NULL: all tenants).
- `queries/credentials.sql` — tenant keys and sealed credentials (used by [credential](credential.md)); `GetCredentialForWorkflow` enforces the project boundary.
- `migrations/` — SQL migrations, numbered `NNNNN_name.sql`, with `-- +goose Up/Down`.
- `queries/` — SQL for sqlc; `sqlcgen/` is generated (`task generate`), never edit it.
- `deploy/postgres/init/01-roles.sql` — creates the `cocon_app` role (also used by integration tests).

## Interfaces / contracts

- Three database roles (`deploy/postgres/init/01-roles.sql`):
  - **`cocon_owner`** owns the schema and runs migrations. Not a superuser, so `FORCE ROW LEVEL SECURITY` binds it too.
  - **`cocon_app`** is the application (`NOBYPASSRLS`).
  - **`cocon_auth`** (`NOLOGIN`, `BYPASSRLS`) owns only `authenticate_token`, which resolves a token hash before a tenant context exists.
  - **`cocon_queue`** (`NOLOGIN`, `BYPASSRLS`) owns only the `SECURITY DEFINER` functions that must see all tenants: `claim_node_runs`, `sweep_expired_node_runs`, `queue_stats`, `resolve_webhook`, `purge_webhook_deliveries`, `due_schedules`, `due_waits`, `resume_tenant`, `due_error_triggers`, `prunable_executions`, `expired_executions`, `unreferenced_blobs`, the three that delete: `prune_audit_events`, `prune_approvals` and `prune_seen_keys`, and `abandon_traces`, which closes stale traces. `cocon_app` may only execute them. Role attributes are not inherited, so membership of `cocon_owner` in `cocon_queue` does not give the owner `BYPASSRLS`.
- **Every state change of an execution** (complete, cancel, replan) locks the execution row first and plans inside the same transaction. Without the lock, two branches finishing together can both miss the Merge (verified by a mutation test).
- **Fencing:** completing, retrying or heartbeating requires the current `lease_token`; otherwise `ErrLeaseLost`.
- **Results:** `CompleteNodeRun` stores `Result` as `succeeded`, `failed` or `cancelled` (`Result.Cancelled`, for runs stopped by a cancel request). A port above `MaxPortBytes` (16 MB) returns `ErrOutputTooLarge` without committing.
- **Planning** is injected as `PlanFunc` (the caller resolves the compiled graph for the version); the store loads run states, calls it and applies `Enqueue`/`Skip`/`Finish`.
- Every tenant-scoped table: `tenant_id uuid NOT NULL`, `ENABLE` + `FORCE ROW LEVEL SECURITY`, policy `tenant_id = app_current_tenant()` for `USING` and `WITH CHECK`.
- `app_current_tenant()` returns NULL when no tenant is set, so queries outside `InTenant` see no tenant rows.
- Migration 00001 sets default privileges so tables created by the owner are granted to `cocon_app` automatically.

## Gotchas

- **RLS and join conditions:** under row-level security Postgres only uses join/filter conditions it can prove leakproof for index lookups; expressions such as `coalesce(a, b)` over columns are not, and silently turn lookups into full scans. Join `node_run_outputs` with `o.node_run_id = nr.id OR o.node_run_id = nr.output_source`; `TestOutputQueriesUseIndexes` (`plans_test.go`) plans these queries as `cocon_app` and fails without an index condition. Check `EXPLAIN` as `cocon_app`, not as a superuser (who bypasses RLS).

- All three roles must exist **before** migrating (the init script creates them in Compose and tests). Local volumes created before this change need `task reset`.
- `claim_node_runs` and `sweep_expired_node_runs` return `SETOF` rows that sqlc cannot type, so they are called with hand-written pgx queries.
- `ListenNodeRuns` uses a dedicated connection outside the pool. `LISTEN` holds its connection forever; taking it from the pool starved claims and commits when several workers shared a small pool (pgx defaults to max(4, CPUs)) and deadlocked CI. Size the pool with `WithMaxConns`.
- `set_config(..., true)` is transaction-local; pooled connections never leak tenant context across requests.
- Superusers bypass RLS even with `FORCE` — never use one as the app role.
- Close the `Migrator` explicitly (`defer func() { _ = m.Close() }()`); it holds its own `database/sql` connection separate from the pgx pool.
