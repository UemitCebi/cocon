---
title: engine/runner module
status: current
summary: Executes workflows — starting executions, the worker (claim, execute with timeout and heartbeat, retry/onError, commit) and the crash sweeper.
related_code:
  - internal/engine/runner
---

# engine/runner

## Responsibility

Ties store, graph, planner and registry together ([engine design §5](../../ENGINE.md)).
`Engine` starts and cancels executions; `Worker` runs node runs; `Sweeper`
recovers work whose lease expired. `cocon serve` runs workers in the `worker`
role and the sweeper in the `scheduler` role (`all` runs both).

## Key files

Package `cocon.xebi.io/internal/engine/runner`.

- `engine.go` — `Engine` (`New`, `Graph` cache keyed by the stored version id, never a recomputed hash, `Plan`, `Start` (validation and stored params in `startParams`, shared with `FireSchedule`; `StartRequest.ExecutionID` presets the id so a caller can subscribe to its events first; `DedupKey` for webhooks; `Trace` links an agent action to its trace, ADR 0045), `Cancel`, `Retry`), trigger selection and input → items, `Downstream` (a node and everything reachable from it, loop bodies included).
- `scheduler.go` — `Scheduler` (`NewScheduler(engine, interval, log)`, `Run`, `Tick`): fires due schedules through `Engine.FireSchedule`, wakes due waits (`store.WakeDue`) and starts error workflows through `Engine.FireErrorTrigger` (mode `error`, at the workflow's single `core.errorTrigger` node, item `execution` {id, workflowId, versionId, mode, error, lastNodeExecuted, url} and `workflow` {id, name}; `url` needs `SetPublicURL`); starts a project's notification workflow about a regression through `Engine.FireRegressionNotice` (mode `regression`, at the manual trigger, item `regression` {task, failures}, `execution` as above and `workflow` {id, name, key}; [ADR 0045](../../decisions/0045-crystallization.md) step 4); any number of schedulers may run. `Engine.FireSchedule` builds the execution (mode `schedule`, trigger item `scheduledAt`/`firedAt`/`timezone`) of the version that is published when it fires.
- `schedules_test.go` — `TestSchedules`: two schedulers racing over a schedule due two hours ago fire it once; overlap skip and allow; republishing keeps or resets the next run time; tenant isolation; deactivation.
- `binary.go` — the input implements `sdk.Blobs` through the store (tenant-scoped); `blobIDs(items)`; outputs that reference blobs the tenant does not have fail the run permanently before commit (`store.CheckBlobs`), the rest are recorded as refs. `StartRequest.Items` (instead of `Input`) starts an execution with items that may carry binary data (webhook bodies, sub-workflow children).
- `binary_test.go` — `TestBinaryData`: HTTP download → sub-workflow → HTTP upload of a PDF, references only in items, refs of parent and child, another tenant can neither open nor forge a reference (`test.forge` node), garbage collection of orphaned and pruned blobs; `TestBinaryDataS3` runs the same on the S3 backend (s3test).
- `offload_test.go` — `TestOutputOffload`: node, sub-workflow and child trigger outputs above the threshold are offloaded and read back by downstream nodes and the parent; small outputs stay inline; pruning and collection.
- `subworkflows.go` — the output implements `subworkflow.Starter` (IDs generated at once; `wait` suspends the run without wake time), the input `subworkflow.Reader` (`store.ChildResults`). `Engine.childParams` validates the target when the run commits (same project, published, one `core.workflowTrigger`, depth ≤ 10; otherwise a permanent error) and builds the children's `StartParams` (mode `subworkflow`, `Parent` only with `wait`). `Engine.Cancel` cancels live children after the commit, recursively.
- `retention_test.go` — `TestRetention`: grace period, `errorsOnly` and `none`, batch size, tenant data retention (only the tenant's own executions), execution deletion that waits for a younger retry.
- `subworkflows_test.go` — `TestSubWorkflows` (once, per item, children that finish while starting, no wait, failed child, invalid targets, depth limit, cancel), `TestSubWorkflowChildrenAtomic` (a lost lease starts no children).
- `errorworkflows_test.go` — `TestErrorWorkflows`: a failed execution starts its error workflow once with the failure's details; cancelled executions and failing error runs do not trigger; unknown, unpublished, other-project and trigger-less error workflows are recorded as failures.
- `waits_test.go` — `TestDurableWaits`: an hour-long wait holds no worker and is woken by the scheduler; approvals resumed (approved branch) and timed out (rejected branch); `execution.resumeUrl` and its token; resuming another tenant's execution; cancelling a waiting execution.
- `dedupe_test.go` — `TestDedupe` ([ADR 0040](../../decisions/0040-deduplication.md)): seen keys skipped, in-run duplicates dropped, a failed run saves no keys and its retry does, scopes separate, null keys fail, a dedupe-only run leaves the state alone, test executions see and save none, expired keys come through and are pruned.
- `state_test.go` — `TestWorkflowState` ([ADR 0032](../../decisions/0032-sync-primitives.md)): saved on success only, `max` never moves back, empty input changes nothing, a failed run saves nothing and its retry does, a concurrent change gives `state_conflict`, mixed kinds and bad keys fail the node, test executions read the given snapshot and never save.
- `worker.go` — `Worker`, `WorkerConfig`, heartbeat, retry/backoff, `onError`, `Sweeper`, the `sdk.Input`/`sdk.Output` adapters. The input implements `sdk.Waker` (from `node_runs.resume`) and the output `sdk.Suspender`: a run that called `sdk.Suspend` is committed as `waiting` (`Result.Wait`, outcome `waiting`; emitted items are discarded; a wait without time must be resumable). Expressions see `execution.resumeUrl` and nodes `ExecutionInfo.ResumeURL` (`Engine.SetPublicURL`). Workflow state ([wfstate](wfstate.md)): expressions see the execution's snapshot as `state`; the input implements `wfstate.Reader` and `wfstate.SeenReader` (none in test executions), the output `wfstate.Writer` and `wfstate.SeenWriter` (keys staged under `$seen`), and staged changes are committed redacted as `store.Result.StateWrites`. `StartRequest.State` sets the snapshot of test executions. The output implements `sdk.UsageRecorder`: recorded usage is summed into `RunMetrics.InputTokens`/`OutputTokens` right after the node returns, so failed runs keep it ([ADR 0035](../../decisions/0035-llm-node.md)). The output also implements `sdk.Responder`: the first response of a run is committed with it, only in `webhook` executions, with secrets redacted from the body.
- `schemas.go` — `inferSchema`: JSON Schema of every stored output and of the trigger's input ([schema](schema.md)); failures only skip the schema.
- `spans.go` — OpenTelemetry spans: `execution.start` (Start, Retry; its context is stored as the execution's traceparent) and one `node <type>` span per attempt, child of the stored context ([tracing](tracing.md)).
- `observer.go` — `Observer` (`Claimed`, `NodeRun`, `LeaseExpired`), the `Outcome*` constants, `Engine.SetObserver` (no-op by default; `internal/metrics` implements it).
- `items.go` — item decoding with exact numbers.
- `runner_test.go` — end-to-end tests against Postgres (testcontainers): loop/split/aggregate, retry, permanent errors, `errorOutput`, timeout, panic, cancel, crash recovery, 30 concurrent executions on 4 workers sharing a 4-connection pool (regression test for listener starvation), retry from a node, run metrics and observer outcomes, tracing.
- `bench_test.go` — `BenchmarkNodeOverhead`, `BenchmarkClaimThroughput` (`task bench`, [benchmarks](../../reference/benchmarks.md)).
- `golden_test.go` — golden workflow tests over `testdata/golden` (`-update` regenerates). Process-level crash tests live in `test/chaos`.

## Interfaces / contracts

- **Start:** `settings.vars` are stored on the execution. The only `core.manualTrigger` is used unless a trigger node is named. Input object → 1 item, array of objects → n items, anything else `ErrInvalidInput`.
- **Worker loop:** claims up to free slots whenever notified (`LISTEN cocon_node_runs`), a slot frees, or every `PollInterval`. Defaults: concurrency 16, lease 30s, poll 2s, tenant cap 32, node timeout 5m.
- **Per run:** load run context → build input → execute with timeout (`settings.timeout` or default) → commit. A heartbeat every lease/3 renews the lease; it cancels the node when the execution is cancelled or the lease is lost (the result is then discarded). Cancellation therefore reaches a running node within lease/3 (10 s with the default 30 s lease, `COCON_WORKER_LEASE`; `cocon run` uses 3 s).
- **Errors:** retryable and attempts left (`settings.retry`) → requeued with backoff (exponential ±20% jitter, or `fixed`; capped by `maxDelay`, default 1m). Otherwise `onError`: `stop` fails the run, `continue`/`errorOutput` emit one error item on `main`/`error`. Timeouts are retryable; panics are recovered as permanent errors.
- **Retry** (ENGINE.md §5.8): `Retry(tenant, execution, fromNode)` keeps every node not in `Downstream(x)` and lets `store.RetryExecution` carry over their succeeded/skipped runs; `ErrRetryNode` for triggers, nodes inside a loop body and unknown nodes.
- **Start errors:** `ErrInvalidInput` (payload not an object/array of objects), `ErrTrigger` (trigger missing or ambiguous), compile errors as `*workflow.ValidationError`.
- **Tenant filter:** `WorkerConfig.TenantID` restricts a worker to one tenant (used by `cocon run`); zero claims across all tenants.
- **Execution info:** `Input.Execution()` carries execution, workflow, mode, node, scope, iteration, attempt, `onError` and the normalized workflow `vars`.
- **Credentials:** `New(store, registry, vault)`; `Input.Credential` takes the slot's `workflow.CredentialRef` (`{"id": …}`, ADR 0022) and resolves it via the vault (same project only), checks the slot's accepted types, caches per run and registers secret values. Persisted errors and outputs of that run are redacted (`[redacted]`).
- **Shutdown:** claiming stops, in-flight runs finish and commit (their context ignores the shutdown signal); if the process is killed, leases expire and the sweeper recovers the runs.
- **Measurements:** each completed attempt stores `store.RunMetrics` (items in/out, output bytes, time in node code) and reports its outcome to the observer; worker logs carry `tenant_id`, `execution_id`, `node_id`, `node_run_id`.
- **Sweeper:** every 10s, idempotent runs with an expired lease are requeued (max 3 crash attempts), others become `interrupted` and fail the execution.

## Gotchas

- `Param`/`NodeParam` convert expression results into the SDK value domain (`sdk.Value`), so `{{ 5 }}` and `5` look the same to a node, and check them against the node type's param schema (`registry.ParamSchema`; code `invalid_param`); expression errors carry code `expression`, node timeouts `timeout`. `output.Emit` rejects lineage that does not point at this run's input items and fails the run.
- `Param` evaluates the node's compiled parameters (from the graph) against item `i` of the first input port; item JSON is normalized once per item (lazily, goroutine-safe). Evaluation errors are permanent.
- `pairing.go` resolves `nodes["<id>"]` for parameters that use it ([ADR 0045](../../decisions/0045-crystallization.md) step 0). From item `i` it finds the source output through the run's input refs (concatenated per port), then follows the item's stored lineage into that run's inputs (`store.RunInputs`), until it reaches the node; `.json` is that item, `.items` all items of that output. Where lineage ends (batch nodes without it, Loop iterations) or for node-level parameters, it uses the first item of the node's output in the node's own scope (the current scope trimmed to the node's loop depth), `main` first. A node that did not run gives `{}` and `[]`. Loaded outputs and inputs are cached per run.
- Input lineage is cleared on load: stored lineage refers to the producer's inputs, not the consumer's.
