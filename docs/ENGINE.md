---
title: cocon Engine Design
status: draft
summary: Execution engine design for slice 1 — persistence model, graph semantics, worker runtime, durability, node SDK.
---

# cocon — Engine Design

**Status:** Draft v0.2 · **Date:** 2026-12-11 · **Parent:** [SPEC.md](SPEC.md) §5–§7
**Scope:** execution engine, persistence model, scheduling, durability, node SDK for slice 1.
Markers as in SPEC.md; engine decisions E1–E5 are in §13.

---

## 1. Design Principles

1. **The graph is the program.** The engine interprets an immutable workflow version deterministically. Durable state = the set of node runs and their outputs.
2. **Pure planner, impure executor.** All scheduling decisions ("what is ready next?") are made by a pure function `Plan(graph, state) → []Action` with no IO. It is trivially unit-testable and deterministic. Workers only do IO: claim, execute, commit.
3. **Postgres is the only source of truth.** Queue, state and outputs live in the same database. They change in the same transaction, so there are no dual writes.
4. **Every state transition is one transaction.** A crash at any point leaves a consistent state that the recovery sweeper can continue from.
5. **Fencing over trust.** A worker may only commit a node run whose lease it still holds.

---

## 2. Core Entities & State Machines

### 2.1 Execution
```
            ┌──────────── cancel ─────────────┐
            ▼                                 │
 queued ─▶ running ─▶ succeeded               │
            │   └───▶ failed                  │
            │   └───▶ cancelled ◀─────────────┘
            └───────▶ waiting  (slice 2a: only suspended node runs left) ─▶ running
```

### 2.2 Node run
```
 pending ─▶ queued ─▶ running ─▶ succeeded
                        │   ▲
                        ▼   │ timer / resume (slice 2a)
                       waiting
   │          ▲          │──────▶ failed
   │          │          │──────▶ interrupted   (lease lost on a non-idempotent node)
   │          └─ retry ──┘
   └────────▶ skipped    (dead path: no input items, see §4.3)
 any non-terminal ─▶ cancelled
```
- `pending` is **not used** (implementation note): the planner creates a run only once it is ready, so waiting nodes have no row yet. Merge and Loop continuations are handled by readiness rules ([planner](architecture/modules/engine-planner.md)).
- Node retry (node error with retry policy) = same row, `attempt + 1`, back to `queued` with `available_at = now() + backoff`.
- Crash retry (lease expired, node idempotent) = same row, `crash_attempt + 1`, back to `queued`. Max 3, then `failed`.

### 2.3 Identity of a node run
`(execution_id, node_id, scope)`, unique.
`scope` is a path for loop iterations (sub-workflows are separate executions linked by `parent_run_id`, ADR 0024): `""` for top level, `"L1#3"` = 3rd iteration of Loop `L1`, `"L1#3/L2#1"` for nested loops.

---

## 3. Persistence Model (slice 1)

*Implemented in slice 1* (migration `00002_executions.sql`); deviations from the sketch below: version IDs are unique **per workflow** (`PRIMARY KEY (workflow_id, id)`), because identical content can exist in several workflows and tenants; `node_runs` has `iteration`, `idempotent` and `loop_done`; `inputs` reference sources by node ID and scope; `tenants.max_running_node_runs` holds per-tenant caps; workers are woken via `NOTIFY cocon_node_runs` whenever a run becomes `queued`.

All tables carry `tenant_id` and are protected by RLS (`tenant_id = current_setting('app.tenant_id')::uuid`). IDs are UUIDv7 (time-ordered → index-friendly).

```sql
-- immutable, content-addressed
workflow_versions (
  id            text PRIMARY KEY,         -- sha256 of the canonical executable content (ADR 0022)
  tenant_id     uuid NOT NULL,
  workflow_id   uuid NOT NULL,
  parent_id     text NULL,
  kind          text NOT NULL,            -- 'published' | 'draft_snapshot'
  definition    jsonb NOT NULL,
  author_id     uuid NOT NULL,
  message       text NULL,
  created_at    timestamptz NOT NULL
)

executions (
  id                   uuid PRIMARY KEY,
  tenant_id            uuid NOT NULL,
  project_id           uuid NOT NULL,
  workflow_id          uuid NOT NULL,
  version_id           text NOT NULL REFERENCES workflow_versions,
  mode                 text NOT NULL,       -- manual | retry | webhook | schedule | error | subworkflow | test | approval | agent
  status               text NOT NULL,
  retry_of             uuid NULL,           -- original execution for retry-from-node
  started_by           uuid NULL,
  vars                 jsonb NOT NULL,      -- immutable execution variables (§6.3)
  settings             jsonb NOT NULL,      -- snapshot: saveData, timeout, concurrency
  error                jsonb NULL,
  traceparent          text NULL,           -- W3C traceparent, links spans across workers
  deadline_at          timestamptz NULL,
  cancel_requested_at  timestamptz NULL,
  created_at, started_at, finished_at  timestamptz
)

node_runs (                                 -- also the job queue (§5.1)
  id             uuid PRIMARY KEY,
  tenant_id      uuid NOT NULL,
  execution_id   uuid NOT NULL REFERENCES executions,
  node_id        text NOT NULL,
  scope          text NOT NULL DEFAULT '',
  status         text NOT NULL,
  attempt        int  NOT NULL DEFAULT 1,
  crash_attempt  int  NOT NULL DEFAULT 0,
  available_at   timestamptz NOT NULL,      -- for queued: earliest start (backoff)
  lease_token    uuid NULL,                 -- fencing token, new per claim
  lease_until    timestamptz NULL,
  worker_id      text NULL,
  inputs         jsonb NOT NULL,            -- refs: [{port, from_node_run, from_port}]
  state          jsonb NULL,                -- node-private state (e.g. Loop cursor)
  output_source  uuid NULL,                 -- retry-from: reuse outputs of this node run
  error          jsonb NULL,
  attempts_log   jsonb NOT NULL DEFAULT '[]', -- error + timing per failed attempt
  metrics        jsonb NULL,                -- itemsIn/itemsOut, outputBytes, durationMs, inputTokens/outputTokens (LLM)
  created_at, started_at, finished_at  timestamptz,
  UNIQUE (execution_id, node_id, scope)
)
-- queue index:
CREATE INDEX node_runs_claim ON node_runs (available_at) WHERE status = 'queued';

node_run_outputs (
  node_run_id  uuid NOT NULL REFERENCES node_runs,
  port         text NOT NULL,
  tenant_id    uuid NOT NULL,
  item_count   int  NOT NULL,
  size_bytes   int  NOT NULL,
  items        jsonb NULL,                  -- inline payload
  blob_ref     text  NULL,                  -- [slice 2] offloaded payload
  schema       jsonb NULL,                  -- inferred JSON Schema (§6.5)
  PRIMARY KEY (node_run_id, port)
)
```
- **Inputs are not copied.** A node run stores references to predecessor outputs. The input is assembled at execution time, so there is no data duplication.
- Offload (slice 2b): outputs larger than `COCON_OFFLOAD_THRESHOLD` (1 MiB) are written to the blob store before the commit transaction; the row keeps `item_count`, `size_bytes`, `schema` and `items_blob` instead of `items`, and readers resolve it transparently.
- Retention (slice 2b, [ADR 0024](decisions/0024-workflow-plumbing.md)): an hourly job nulls `node_run_outputs.items` per `saveData` (after 1 h) and the tenant's data retention, and deletes executions after the tenant's execution retention, in batches. Partitioning by month stays a later optimization.
- Size limits (slice 1): max 16 MB inline per port, configurable max items per port. Beyond that → node error. (Blob offload comes in slice 2.)

---

## 4. Graph Semantics

### 4.1 Compile step
On publish (and when a draft is run), the definition is compiled into an immutable, cached `Graph`:
- node index, adjacency per port, topological order (back-edges only into Loop nodes),
- loop bodies (regions) resolved and validated,
- expressions parsed and compiled (`expr`), parameter schemas validated,
- node types resolved to `type@version` implementations.

The cache key is `version_id` (content hash), so the cache never needs invalidation.

*Implemented in slice 1:* structural validation (`internal/workflow`) and graph compilation (`internal/engine/graph`) — see the [workflow](architecture/modules/workflow.md) and [engine/graph](architecture/modules/engine-graph.md) module pages for the exact rules. Version IDs are `sha256:<hex>`. Expression compilation and parameter schema validation follow with the expression and SDK steps.

### 4.2 Readiness
A node `N` in scope `s` is **ready** when every input port is **resolved**: all connections into that port come from node runs in scope `s` (or an outer scope) that are terminal (`succeeded` or `skipped`).

**Multiple connections into one port** → items are **concatenated once**, ordered by connection order in the definition. The node runs **once**. (This differs from n8n, which runs the node once per arriving branch, a frequent source of confusion.)

### 4.3 Run policy & dead paths
After readiness, the node's `RunPolicy` decides:

| Policy | Runs when | Default for |
|---|---|---|
| `AnyItems` | at least one input item across all ports; otherwise **skipped** | almost all nodes |
| `Always` | always, even with zero items | Merge (`waitAll` mode), Aggregate, NoOp-like sinks, nodes with `alwaysRun: true` setting |

A **skipped** node emits zero items on all ports, so skipping propagates down the path (dead-path elimination). Example: an IF whose `false` port is empty → everything only reachable via `false` is skipped, and a downstream Merge still runs because its policy is `Always`. Skipped node runs are persisted (no job) so the execution view shows them.

### 4.4 Execution completion
An execution is terminal when no node run is `pending | queued | running`:
- any node `failed`/`interrupted` with `onError: stop` → execution `failed` (the failing node stops *its* path immediately; independent parallel branches already running are allowed to finish, new ones are not started),
- otherwise `succeeded`.

### 4.5 Loop node
Ports: inputs `main`, `continue` (back-edge); outputs `loop`, `done`. Parameter `batchSize` (default 1), `maxIterations` (safety, default 10 000).

- **Body** = all nodes reachable over forward edges from `L.loop` (back-edges into `continue` ports excluded). Validation rejects nodes that are both inside the body and reachable from `L.done`, bodies of different loops that overlap without nesting, and back-edges that do not come from the loop's own scope (a nested loop is left via its `done` output).
- First run (scope `s`): split input into batches, store the cursor in `state`, emit batch 1 on `loop` → body runs in scope `s/L#1`.
- When all body runs in `s/L#k` are terminal → the planner creates the continuation run of `L` (scope `s/L#k+1`, `pending` → `queued`). It appends the `continue` items to its accumulated state and emits the next batch.
- After the last batch: emit all accumulated `continue` items on `done` in scope `s`.
- Each iteration is checkpointed, so a crash resumes at the current iteration, not from the start.

---

## 5. Worker Runtime

### 5.1 Queue = `node_runs` **[DECIDED, ADR 0014]**
Because a node run *is* the unit of work, the `node_runs` table doubles as the queue. This avoids a second state store (River/DBOS job tables) and keeps enqueue + state change in one row. The slice 0 spike (`spikes/queue`) measured about 2,000 node runs/s with 16 slots on one worker and a p50 enqueue→start latency of 1.9 ms with LISTEN/NOTIFY. It also showed that the execution row lock in §5.3 is mandatory: without it, concurrent fan-in lost the Merge in 198 of 200 runs. The claim/sweeper functions are owned by `cocon_queue`, which sees all tenants through role policies that apply only inside its functions (ADR 0047; ADR 0014 originally used `BYPASSRLS`).

**Claim** (via a `SECURITY DEFINER` function, because workers claim across tenants; the owner `cocon_queue` sees all tenants' node runs through its role policy, ADR 0047):
```sql
WITH c AS (
  SELECT id FROM node_runs
  WHERE status = 'queued' AND available_at <= now()
  ORDER BY available_at
  LIMIT $free_slots
  FOR UPDATE SKIP LOCKED)
UPDATE node_runs nr
SET status = 'running', lease_token = gen_random_uuid(),
    lease_until = now() + $lease, worker_id = $worker, started_at = coalesce(nr.started_at, now())
FROM c WHERE nr.id = c.id
RETURNING nr.id, nr.tenant_id, nr.execution_id, nr.lease_token;
```
Everything after the claim runs in transactions with `SET LOCAL app.tenant_id`, so RLS applies.

**Wake-up:** `LISTEN cocon_jobs`; the commit that enqueues runs issues `NOTIFY`. Polling every 1–2 s is the fallback.

*Implemented in slice 1:* the channel is `cocon_node_runs`, notified by a trigger whenever a run becomes `queued`; workers also claim when a slot frees and every 2 s (see the [runner module](architecture/modules/engine-runner.md)).

**Fairness (slice 1):** a per-tenant cap on running node runs (`tenant_limits` counter, checked in the claim function). Weighted fair queuing comes later.

### 5.2 Go structure
```
Worker
 ├─ dispatcher goroutine   LISTEN/poll → claim up to free slots (semaphore, size = worker concurrency)
 ├─ executor goroutines    one per claimed node run
 │    ├─ load graph (cache by version_id), assemble inputs, resolve credentials
 │    ├─ heartbeat goroutine: extend lease every lease/3; response carries cancel flag
 │    ├─ run node: ctx with node timeout + cancellation
 │    └─ commit transaction (§5.3)
 └─ shutdown: stop claiming → wait for in-flight (grace period) → leases expire otherwise
Sweeper (role=scheduler; several may run)
 ├─ expired leases → requeue (idempotent) or mark interrupted (non-idempotent)
 ├─ execution deadlines → cancel
 ├─ [slice 2a] schedule triggers (due rows claimed with SKIP LOCKED, no leader election)
 └─ [slice 2a] durable timers (wake waiting node runs, execution lock first)
```

### 5.3 Commit transaction
```
BEGIN; SET LOCAL app.tenant_id = $tenant;
SELECT … FROM executions WHERE id = $exec FOR UPDATE;          -- serializes commits per execution
UPDATE node_runs SET status = $result, finished_at = now(), …
  WHERE id = $nr AND lease_token = $token;                     -- fencing: 0 rows → lease lost → ROLLBACK
INSERT INTO node_run_outputs …;
actions := Plan(graph, loadState(exec))                        -- pure function
apply actions: INSERT node_runs (queued | pending | skipped), UPDATE executions (status), …
COMMIT; NOTIFY cocon_jobs;
```
The execution row lock prevents the classic race where two parallel branches finish at the same time and both (or neither) schedule the Merge.

### 5.4 Planner
```go
type State struct { Runs map[RunKey]RunInfo /* status, port item counts */ ; Cancelled bool }
type Action interface{ isAction() } // Enqueue{Node, Scope, Inputs, AvailableAt} | Skip{…} | Pending{…} | FinishExecution{Status, Error}
func Plan(g *Graph, s State) []Action
```
It needs only item **counts** per port, never payloads, so loading state stays cheap. Deterministic: actions follow scope order, then topological order (ties by node id, ADR 0022).

*Implemented in slice 1* (`internal/engine/planner`, see its [module page](architecture/modules/engine-planner.md)). Actions are `Enqueue{Key, Inputs, Iteration}`, `Skip{Key, Inputs}` and `Finish{Status, Reason}`; skips cascade within one call; a stalled execution finishes as `failed` with a reason instead of succeeding.

### 5.5 Retries & errors
*Implemented in slice 1* (`internal/engine/runner`): backoff is exponential with ±20% jitter (or `fixed`), capped by `maxDelay` (default 1 min); node timeouts count as retryable; panics in node code are recovered as permanent errors. Per-run errors with `continue`/`errorOutput` emit one error item. Error items: per item `{"error": {"message", "code", "retryable", "itemIndex"}, "json": <input item>}`, per run `{"error": {"message", "code", "retryable"}}` ([ADR 0022](decisions/0022-one-way-doors.md)).

- Node returns an error → classified by the SDK: `Retryable` (default for network errors, HTTP 429/5xx) or `Permanent`.
- Retryable and attempts left → `queued`, `available_at = now() + backoff(attempt)` with jitter; the attempt is recorded in `attempts_log`.
- Otherwise apply `onError`: `stop` → `failed`; `continue` → `succeeded` with error items on `main`; `errorOutput` → `succeeded` with error items on port `error`.
- In `perItem` mode, errors are per item: with `continue`/`errorOutput`, only failing items are diverted; the others continue.

### 5.6 Crash recovery & idempotency
- Lease expired and node type `Idempotent: true` → requeue (`crash_attempt + 1`, max 3).
- Lease expired and `Idempotent: false` → `interrupted` → execution `failed` with reason "interrupted; may or may not have run". The user can retry from that node.
- Every node gets an **idempotency key** `{execution_id}:{node_id}:{scope}` (stable across attempts). Nodes pass it to APIs that support it (e.g. `Idempotency-Key` header option in the HTTP node).

### 5.7 Cancellation & timeouts
- `POST /executions/{id}/cancel` → sets `cancel_requested_at`, marks `queued`/`pending` runs `cancelled`, `NOTIFY`; running nodes see the cancel flag on their next heartbeat (or immediately via LISTEN) → `ctx` cancelled. A running node that returns a wait after the cancel request is cancelled instead of waiting, so the execution finishes as `cancelled`.
- Node timeout (default 5 min, configurable) and execution deadline (default 1 h, configurable per workflow/tenant).

### 5.8 Retry from node & draft runs
- **Retry from node X:** new execution (`mode=retry`, `retry_of`), same `version_id` and `vars`. Node runs that succeeded or were skipped and are not downstream of X are inserted unchanged with `output_source` pointing to the run that produced the outputs (no copying; a retry of a retry points at the first run, not at a copy). X, its downstream nodes and every node that failed or never ran are then planned by the normal planner, in the same transaction.
- **Rejected:** X is a trigger (start a new execution instead), X is inside a loop body (retry from the loop node: iterations are scoped runs that cannot be partly reused), X is unknown, or the original execution is still running (409; cancel it first). The original execution is never changed.
- Because versions are immutable, a retry reruns the same definition: it helps with transient faults (a remote API was down, an interrupted non-idempotent node, a fixed credential), not with a bug in the workflow, which needs a new version and a new execution.
- **The same mechanism powers partial runs later** (UI: "execute up to here", pinned data): seed outputs + start nodes.
- **Manual run of a draft:** the draft is snapshotted as a `draft_snapshot` version (content-addressed, so it is free if unchanged) and executed. Drafts can be tested without publishing. Triggers (slice 2) only ever use the published version.

---

## 6. Data Handling

### 6.1 Item encoding
- `Item.JSON` is `map[string]any` decoded with numbers preserved, so large IDs are never corrupted (a classic JS/n8n issue). Nodes see one value domain: nil, bool, string, `json.Number`, `[]any`, `map[string]any` ([ADR 0022](decisions/0022-one-way-doors.md)).
- *Implemented in slice 1:* all numbers decode as `json.Number` (`sdk.DecodeJSON`), which is exact and simpler; typed access goes through `ParamInto`. Node state is decoded the same way. Inside expressions numbers are `int` (fits int64) or `float64`; integers beyond int64 are strings ([ADR 0022](decisions/0022-one-way-doors.md)).
- Evaluate `encoding/json/v2` (if stable in the Go version at project start) for speed and stricter semantics.
- Canonical JSON for content hashes of definitions: RFC 8785 with exact number normalization, over the executable content only (no workflow name, no `ui`); the bytes are stored in `workflow_versions.content` ([ADR 0022](decisions/0022-one-way-doors.md)).

### 6.2 Input assembly
`inputs` refs → load `node_run_outputs` rows (following `output_source`) → concatenate per port → iterator over items. Slice 1 loads fully into memory; the `iter.Seq` API allows chunked streaming later.

### 6.3 Execution variables (slice 1)
`vars` are **immutable during an execution**: defined in workflow settings (static values or expressions evaluated at start against trigger input and `env`) and stored on the execution row. *Slice 1 so far:* static values only (`settings.vars`); expressions in vars are rejected by validation. Mutable variables written by nodes are deferred: parallel branches writing the same key are inherently nondeterministic.

### 6.4 Expression context
`json`, `binary`, `item` (index, lineage), `nodes["<node id>"].json` (by node id, [ADR 0022](decisions/0022-one-way-doors.md); paired item via lineage, falling back to the first item; `.all()` for all items), `vars`, `env` (tenant/project-scoped variables, non-secret), `execution` (`id`, `mode`, `startedAt`), `now()`, helpers (date, string, math, JSON path). Compiled per version, evaluated per item. Evaluation errors are node errors pointing at the parameter path.

*Implemented in slice 1* (`internal/expression`, [ADR 0016](decisions/0016-expression-semantics.md)): `json`, `item.index`, `vars` (static `settings.vars`), `execution`, `state` (the workflow state snapshot, [ADR 0032](decisions/0032-sync-primitives.md)) and expr's builtins (without `duration`/`timezone`); dates via `now`, `date`, `formatDate`, `dateAdd`, `dateDiff` with LDML patterns in the workflow time zone. Method calls on values are compile errors; `1/0` and durations are evaluation errors; `{{ "{{" }}` is the escape for a literal `{{`. A conformance corpus pins the semantics ([ADR 0022](decisions/0022-one-way-doors.md)). `nodes["<id>"]` is implemented ([ADR 0045](decisions/0045-crystallization.md) step 0) with `.json` and `.items` (instead of `.all()`, because method calls are compile errors); IDs must be literals and upstream. `binary` and `env` are not implemented yet.

### 6.5 Schema inference
After a node run, the engine infers a JSON Schema per port from up to N items (union of shapes, types, optional fields) and stores it. The API exposes "latest known schema per node and port" for autocomplete. A node's declared output schema takes precedence.

*Implemented* ([schema module](architecture/modules/schema.md)): inference from the first 100 items at commit (and for the trigger's input), stored in `node_run_outputs.schema` (migration 00009); `GET /v1/workflows/{id}/schemas` reads the newest per node and port from the workflow's last 50 executions (a bounded read instead of a per-workflow table updated on every commit, which would be a write hotspot); node run details include `schemas` and `inputs`. Declared output schemas (`SchemaProvider`, e.g. Postgres table columns) come later.

### 6.6 Redaction
Credential values are never part of items. Nodes must not emit them. The engine additionally scrubs known secret values from errors/logs before persisting. *Implemented:* the worker replaces secret field values of credentials used by the run (raw and JSON-escaped, ≥ 4 characters) with `[redacted]` in persisted errors and outputs.

---

## 7. Node SDK (`pkg/sdk`)

```go
package sdk

type Node interface {
    Describe() Description
    Execute(ctx context.Context, in Input, out Output) error
}

type Description struct {
    Type        string        // "http.request"
    Version     int           // 1
    DisplayName string
    Category    string        // trigger | action | transform | flow | ai | util
    Inputs      []Port        // name, display name, optional schema
    Outputs     []Port
    Params      *Schema       // JSON Schema 2020-12 + x-cocon-* UI hints (widget, displayIf, expressionAllowed)
    Credentials []CredentialRequirement
    Mode        Mode          // PerItem | Batch
    RunPolicy   RunPolicy     // AnyItems | Always
    Idempotent  bool
}

// Optional: dynamic output schema from params (e.g. Postgres table columns).
type SchemaProvider interface {
    OutputSchema(ctx context.Context, params map[string]any, creds CredentialResolver) (map[string]*Schema, error)
}

type Input interface {
    Items(port string) iter.Seq2[int, Item]
    Param(name string, itemIndex int) (any, error)  // evaluates expressions for that item
    ParamInto(name string, itemIndex int, dst any) error
    Credential(name string) (Credential, error)     // decrypted, typed via Decode(&dst)
    Execution() ExecutionInfo                        // ids, scope, IdempotencyKey()
    State() StateStore                               // node-private durable state (Loop)
    Logger() *slog.Logger                            // captured into node run logs
}

type Output interface {
    Emit(port string, item Item, from ...ItemRef)   // lineage optional in Batch mode
    EmitError(port string, itemIndex int, err error)
}

// Helper for the common case: the SDK loops, evaluates params per item,
// sets lineage, applies per-item error handling.
func PerItem(fn func(ctx context.Context, it ItemContext) ([]Item, error)) Executor

// Error classification
func Retryable(err error) error
func Permanent(err error) error
```
- Registration: `registry.Register(httpnode.New())`; the type key is `type@version`. Multiple versions of a type can coexist.
- `GET /v1/node-types` serves the descriptions; the UI renders forms from `Params`.
- The WASM plugin ABI (later) maps 1:1 onto `Describe`/`Execute` with host functions for `Input`/`Output`.

### 7.1 Credential types
Defined like nodes: `Type`, JSON Schema of fields (marked `secret`), optional `Test(ctx)` method ("Test connection"). Slice 1 types: `httpBasic`, `httpBearer`, `httpHeader`, `httpQuery`, `oauth2ClientCredentials`, `postgres`, `llmProvider` (slice 2).

*Implemented so far:* `sdk.CredentialType` (fields with `Secret`/`Required`, `Validate`), node slots `Description.Credentials`, `Input.Credential(slot)`; types `httpBasic`, `httpBearer`, `httpHeader`, `httpQuery`, `oauth2ClientCredentials` ([ADR 0034](decisions/0034-oauth2-client-credentials.md)), `postgres`, `llmProvider` ([ADR 0035](decisions/0035-llm-node.md)), `smtp` ([ADR 0036](decisions/0036-email-send.md)), `s3` ([ADR 0037](decisions/0037-s3.md)), `sftp` ([ADR 0039](decisions/0039-sftp.md)), `imap` ([ADR 0041](decisions/0041-imap.md)). Storage and encryption: [ADR 0018](decisions/0018-credentials-and-outbound-http.md). `Test(ctx)` is not implemented yet.

### 7.2 Code node contract
```js
// input: items = [{ json, binary }], globals: $vars, $execution, console
return items.map(i => ({ json: { ...i.json, total: i.json.price * i.json.qty } }));
```
- Mode `Batch` by default (whole list in, list out), `perItem` mode optional (`item` instead of `items`).
- Sandbox interface `Sandbox.Run(ctx, code, input, Limits{MemoryMB: 64, Timeout: 5s}) (output, logs, error)`, implemented with `modernc.org/quickjs`, one fresh VM per invocation ([ADR 0015](decisions/0015-code-node-modernc-quickjs.md)). User code is compiled via `new Function("items", "$vars", code)`; user errors return as data with line numbers. Reference implementation: `spikes/sandbox/`.
- No network or filesystem in slice 1. `console.log` goes to node run logs (size-capped).
- *Implemented in slice 1* ([module](architecture/modules/nodes-codenode.md)): user code also gets `$execution`; perItem code gets `item` and returns an item, an array or `null`; a stack limit of 5,000 JS frames keeps deep recursion from crashing the worker; `{{` in code is refused at save time.
- *Binary data* ([ADR 0044](decisions/0044-code-node-binary.md)): items carry `binary` (name → `{id, fileName, mimeType, size}`); `readBinary: "text" | "base64"` preloads the content as `data` (at most 8 MiB per invocation), still without host functions. Returned items pass on input files by `id`; code cannot create files.

---

## 8. Slice 1 Node Specifications (short)

| Node | Mode | Policy | Idem. | Notes |
|---|---|---|---|---|
| `core.manualTrigger@1` | — | — | ✓ | Emits API input payload as items (object → 1 item, array → n items). |
| `http.request@1` | PerItem | AnyItems | ✗ (implemented: always non-idempotent; per-method later) | Method, URL, query, headers, body (json/form/raw), auth via credential, response mode (json/text/binary-later), pagination (later), `concurrency`, timeout, idempotency-key option, SSRF-guarded client. |
| `postgres.query@1` | PerItem or Batch | AnyItems | SELECT ✓, writes ✗ | Operations: execute query (parameterized only, `$1` bound from expressions), insert, update, upsert. Output schema from table metadata. *Implemented:* PerItem, always non-idempotent, statement shape checked at save time; output schema later ([module](architecture/modules/nodes-pgnode.md)). |
| `core.set@1` | PerItem | AnyItems | ✓ | Assign fields (dot paths), keep/drop other fields. |
| `core.if@1` | PerItem | AnyItems | ✓ | Condition (expression or condition builder) → `true` / `false`. |
| `core.switch@1` | PerItem | AnyItems | ✓ | Rules → n outputs + `fallback`. *Implemented:* `rules: [{output, condition}]` (output ports derived from the rules, max 32), `allMatching`. |
| `core.filter@1` | PerItem | AnyItems | ✓ | Keeps matching items; optional `discarded` output. |
| `core.merge@1` | Batch | Always | ✓ | Modes: append, combine by field, combine by position, choose branch. |
| `core.loop@1` | Batch | Always | ✓ | §4.5. |
| `core.splitOut@1` | PerItem | AnyItems | ✓ | Array field → items; binary data kept, or one file per item with `binaryFromField`. |
| `core.aggregate@1` | Batch | Always | ✓ | Items → one item (collect fields / all data). |
| `core.code@1` | Batch/PerItem | AnyItems | ✓ (pure) | §7.2. *Implemented* ([module](architecture/modules/nodes-codenode.md)). |
| `core.wait@1` | Batch | AnyItems | ✓ | In-process up to 60 s in slice 1. Slice 2a: modes duration, until, resume; durable above 5 s (the run is `waiting`, no worker held). |
| `core.approval@1` | Batch | AnyItems | ✓ | Slice 2a. Waits for a resume with `{approved}`; ports `approved`, `rejected` (timeouts reject). |
| `core.executeWorkflow@1` | Batch | AnyItems | ✓ | Slice 2b. Starts children in the transaction that suspends the run; the last child to finish makes the run due ([ADR 0024](decisions/0024-workflow-plumbing.md)). |
| `core.workflowTrigger@1` | — | — | ✓ | Slice 2b. Start of a sub-workflow. |
| `core.errorTrigger@1` | — | — | ✓ | Slice 2b. Started by the scheduler from the `error_triggers` outbox when a workflow naming this one in `settings.errorWorkflow` fails ([ADR 0024](decisions/0024-workflow-plumbing.md)). |
| `core.scheduleTrigger@1` | — | — | ✓ | Slice 2a. Cron or interval in the workflow time zone, fired by the scheduler role (`FOR UPDATE SKIP LOCKED`, catch-up once, overlap skip/allow). |
| `core.webhookTrigger@1` | — | — | ✓ | Slice 2a. Started by the API (`/v1/hooks/{tenant}/{path}`), never executed; emits the request as one item ([ADR 0023](decisions/0023-triggers-and-durable-waits.md), [module](architecture/modules/nodes-webhook.md)). |
| `core.respondToWebhook@1` | Batch | AnyItems | ✓ | Slice 2a. Answers the request of a `webhook` execution once; items pass through. |
| `core.noop@1` | Batch | AnyItems | ✓ | |
| `core.stopAndError@1` | Batch | AnyItems | ✓ | Fails execution with a configured message. |
| `util.dateTime@1` | PerItem | AnyItems | ✓ | Slice 2c. Format, add/subtract, diff, start of period; time zones and patterns ([module](architecture/modules/nodes-util.md)). |
| `util.extractFromFile@1` | PerItem | AnyItems | ✓ | Slice 2c. Binary CSV/JSON/XML/text → items. |
| `util.convertToFile@1` | Batch | AnyItems | ✓ | Slice 2c. All items → one CSV/JSON/XML/text file. |
| `util.crypto@1` | PerItem | AnyItems | ✓ | Slice 2c. Hash, HMAC (`hmacSecret` credential), UUID, random bytes. |
| `util.compression@1` | PerItem | AnyItems | ✓ | Slice 2c. gzip and zip, with entry and size limits on decompression. |
| `slack.api@1` | PerItem | AnyItems | ✗ | Slice 2c, declarative ([ADR 0025](decisions/0025-declarative-nodes.md), [module](architecture/modules/nodes-declarative.md)). Post/update message, list channels, get user; `slackApi` bot token. |

---

## 9. API Surface (engine-related, slice 1)
```
POST   /v1/workflows/{id}/executions        {input, version: "published"|"draft"|<id>} → 202 {executionId}
GET    /v1/executions?workflowId=&status=   cursor pagination
GET    /v1/executions/{id}                  status, node run summary (+ ?include=data)
GET    /v1/executions/{id}/node-runs/{nodeId}?scope=   input/output items, error, attempts, logs
POST   /v1/executions/{id}/cancel
POST   /v1/executions/{id}/retry            {fromNodeId}
GET    /v1/node-types
GET    /v1/workflows/{id}/schemas           latest known schema per node/port
```
CLI: `cocon run workflow.json --input data.json [--watch]` runs an embedded engine against the configured Postgres and prints a node-by-node summary.

*Implemented in slice 1* (see the [api module](architecture/modules/api.md) and `api/openapi.yaml`): executions are started and listed under `/v1/workflows/{id}/executions`; node run details live at `/v1/executions/{id}/node-runs/{nodeId}`; drafts (`PUT /v1/workflows/{id}/draft` with `baseRevision`), publish, rollback, versions and publications, credentials, credential types and node types are available. Retry is `POST /v1/executions/{id}/retry` (202 with the new execution). `GET /v1/workflows/{id}/schemas` serves inferred schemas (§6.5).

*Slice 2a* ([ADR 0023](decisions/0023-triggers-and-durable-waits.md)): `POST /v1/workflows/{id}/activate` and `/deactivate`, `GET /v1/workflows/{id}/triggers`, and the public webhook endpoint `/v1/hooks/{tenant}/{path}` (any of GET, POST, PUT, PATCH, DELETE). Durable waits: `POST /v1/executions/{id}/resume` and the public resume URL `/v1/resume/{id}/{token}/{nodeId}` (`execution.resumeUrl` in expressions). A webhook starts an execution with mode `webhook` of the version that is published at that moment; publish and rollback of an active workflow resync its webhook registrations in the same transaction.

---

## 10. Observability
- OTel: one trace per execution (`traceparent` stored on the execution row), one span per node run attempt, attributes `tenant.id`, `workflow.id`, `node.type`, `items.in/out`.
- Metrics: queue depth and age (by tenant), claim latency, node duration histogram by type, failures by type, lease expiries.
- Logs: `slog` JSON with `execution_id`, `node_run_id`, `tenant_id`.

*Implemented* ([ADR 0020](decisions/0020-observability.md), [metrics module](architecture/modules/metrics.md)): Prometheus metrics on `COCON_METRICS_ADDR` (claim latency, node duration by type and outcome, lease expiries, queue depth and age per tenant via `queue_stats()`, HTTP by route), `node_runs.metrics` per run, worker logs with `tenant_id`/`execution_id`/`node_id`/`node_run_id`. Traces ([tracing module](architecture/modules/tracing.md)): OTLP/HTTP when `OTEL_EXPORTER_OTLP_ENDPOINT` is set; `otelhttp` request span (renamed to the route) → `execution.start` (its context stored in `executions.traceparent`) → one `node <type>` span per attempt, attributes prefixed `cocon.`; `trace_id` in access and worker logs.

---

## 11. Testing Strategy
- **Planner unit tests** (pure): table-driven graphs + states → expected actions; property tests (no node runs twice per scope, determinism, termination).
- **Golden workflow tests:** `testdata/*.workflow.json` + input → expected outputs per node; run against real Postgres via testcontainers-go. *Implemented in `internal/engine/runner/testdata/golden`.*
- **Chaos tests:** kill a worker mid-node (idempotent and non-idempotent), lease expiry, concurrent commits on Merge. *Implemented in `test/chaos` (real processes, SIGKILL/SIGSTOP; `task test:chaos`, own CI job).*
- **RLS tests:** every repository query run as tenant A against tenant B data must return nothing.
- **Sandbox tests:** memory bomb, infinite loop, prototype tricks → bounded failure.
- **Benchmarks:** engine overhead per node, claim throughput with N workers. *Implemented: `task bench`, baseline and findings in [benchmarks](reference/benchmarks.md).*

---

## 12. Implementation Order (slice 1)
1. Definition model, validation, compiler → `Graph` (pure, fully tested).
2. Planner (pure) incl. dead paths, Merge, Loop.
3. Schema + migrations + RLS + repositories (sqlc).
4. Worker: claim, execute, commit, heartbeat, sweeper. *(done)*
5. SDK + core nodes (Set, IF, Switch, Filter, Merge, NoOp, Stop, SplitOut, Aggregate, Loop). *(done except IF, Switch, Filter, which need expressions)*
6. Expressions. *(done, without `nodes[...]` and `env`; IF, Switch, Filter added)*
7. HTTP node + credentials + SSRF client. *(done; OAuth2 client credentials, concurrency, pagination and binary responses later)*
8. Postgres node. *(done; batch mode, transactions across items and output schemas later)*
9. Code node. *(done; reading binary data done in slice 5a, ADR 0044; `require`/`fetch` host functions and writing files later)*
10. API + CLI, retry-from-node, cancellation. *(done: 10a `cocon run`, 10b auth/users/tokens/projects/members ([ADR 0019](decisions/0019-authentication-and-authorization.md)), 10c workflows/drafts/publish/rollback, executions and credentials API, 10d retry-from-node)*
11. Observability, benchmarks, chaos tests. *(done: 11a logs and metrics, 11b traces, 11c chaos and golden tests, 11d benchmarks)*

---

## 13. Engine Decisions (formerly open questions, defaults accepted 2026-12-11)
| # | Question | Decision |
|---|---|---|
| E1 | Mutable execution variables: needed in slice 1? | No, immutable `vars` only |
| E2 | Multiple connections into one port: concatenate once (vs n8n: run once per branch)? | Concatenate once |
| E3 | Interrupted non-idempotent node: fail execution, or park it as "needs decision" (resume/skip/fail)? | Fail, offer retry-from-node |
| E4 | Allow manual runs of drafts without publishing? | Yes |
| E5 | Default limits: node timeout 5 min, execution 1 h, 16 MB per port, Code 64 MB / 5 s? | As listed |
