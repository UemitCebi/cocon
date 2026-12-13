---
title: 0024 Error workflows, sub-workflows, retention and binary data
status: current
summary: Failed executions start the workflow named in settings.errorWorkflow through an outbox drained by the scheduler (never for executions that are themselves error runs). Execute Sub-Workflow starts child executions of a published workflow in the same project in the same transaction that suspends the parent run; the last finishing child wakes the parent. saveData and tenant retention prune item payloads and later delete executions in scheduler batches. Binary data lives in a per-tenant content-addressed blob store (filesystem first) referenced from items; large outputs are offloaded there.
---

# 0024. Error workflows, sub-workflows, retention and binary data

- **Status:** accepted
- **Date:** 2026-12-13

## Context

Slice 2b ([SPEC §4.3](../SPEC.md#43-slice-2--production-use)) adds the
plumbing that real workflows need: being told about failures, composing
workflows, keeping the database from growing forever, and handling files.
All four touch the execution lifecycle in the store, so they share one
constraint: the execution row lock serializes commits, and lock order is
execution before node runs (ADR 0014). Nothing may lock a second execution
while holding the first, or two executions can deadlock.

## Decision

**Error workflows**
- `settings.errorWorkflow` names a workflow (by ID) in the **same project**.
  Same project keeps permissions simple: whoever may edit the failing
  workflow may already edit the error workflow.
- When an execution finishes `failed`, the same transaction writes an
  `error_triggers` outbox row, if the version's settings name an error
  workflow. The scheduler drains the outbox (`SKIP LOCKED`) and starts the
  error workflow's **published** version with mode `error` at its
  `core.errorTrigger@1` node. Cancelled executions do not trigger it.
- The trigger item is `{execution: {id, workflowId, versionId, mode, error,
  lastNodeExecuted, url}, workflow: {id, name}}`.
- Executions with mode `error` never trigger an error workflow, so error
  workflows cannot loop.
- If the error workflow is missing, unpublished, in another project or has
  no Error Trigger, the outbox row records why and is not retried; the
  failure is logged and counted.

**Sub-workflows**
- `core.executeWorkflow@1` runs the **published** version of a workflow in
  the **same project** (callable workflows across projects come later, ADR
  0011). The child starts at its `core.workflowTrigger@1` node with the
  parent node's items: all items in one child (`mode: once`) or one child
  per item (`mode: perItem`, at most 100 children per run).
- With `wait: true` (default) the parent run suspends durably (ADR 0023).
  The children are created **in the same transaction** that suspends the
  parent run, so a crash can neither lose them nor start them twice, and a
  child cannot finish before its parent waits.
- When a child finishes, its finishing transaction locks the parent's
  **node run row** (never the parent execution), and if no sibling is still
  live, sets the parent run due (`available_at = now()`, `resume.reason =
  children`). The scheduler then wakes it like any due wait. Lock order stays
  safe: nobody holds a parent run row while waiting for a child execution.
- On wake the node reads its children's results: for each child the status,
  its last node's main output (as for webhook `lastNode`) and its error. A
  failed child fails the node (subject to its `onError` setting). With
  `wait: false` the node emits `{executionId}` per child and does not wait.
- Child executions record `parent_run_id` and a `depth`; depth is capped at
  10, which also stops recursion. Cancelling an execution cancels its live
  children after the commit, recursively (best effort; a child that
  finishes against a finished parent is ignored).

**saveData and retention**
- Item payloads are needed while an execution runs, so `saveData` is applied
  after it finishes, by a scheduler job: `errorsOnly` drops the payloads of
  every finished execution that did not fail, `none` of all of them. Counts, statuses
  and errors stay. The job waits a grace period (1 h) so webhook answers and
  parent sub-workflow runs can still read the outputs.
- Each tenant has `data_retention_days` (payloads, default 30) and
  `execution_retention_days` (whole executions, default 90), changed through
  `PATCH /v1/tenant` (`tenant:manage`). Executions keep `data_pruned_at` so
  the API can tell pruned from empty outputs.
- The jobs work in batches: `SECURITY DEFINER` functions owned by
  `cocon_queue` only list candidates across tenants; pruning and deleting
  run in tenant transactions under RLS. An execution that a retry still
  copies outputs from is deleted only after that retry.
  Partitioning by month stays a later optimization.

**Binary data**
- `sdk.Item` gains `Binary map[string]BlobRef`. A `BlobRef` holds a blob ID
  (`sha256:<hex>`), size, MIME type and file name; the bytes never sit in
  item JSON.
- Blobs are content-addressed **per tenant** (`{root}/{tenant}/{aa}/{hash}`
  on the filesystem; an S3 backend comes later behind the same interface).
  Nodes reach them through an optional SDK interface (`sdk.Blobs`:
  `PutBlob`, `OpenBlob`); the runner refuses refs of other tenants.
- `blob_refs(execution_id, blob_id)` records which execution uses which
  blob; deleting executions removes the refs, and a collector deletes
  blobs without refs older than a day.
- Outputs larger than `COCON_OFFLOAD_THRESHOLD` (default 1 MiB) are stored
  as a blob, and `node_run_outputs` keeps only the reference.
- The HTTP Request node can return the response as binary, the webhook
  trigger turns non-JSON bodies into binary items, and
  `GET /v1/executions/{id}/blobs/{blobId}` downloads a blob
  (`execution:read`).

## Consequences

- Error workflows and child wake-ups add up to one scheduler tick (1 s) of
  latency; in exchange no transaction ever locks two executions.
- Sub-workflows across projects, input schemas for callable workflows and
  an S3 blob backend are left open but fit the same shapes.
- With `saveData: none`, failures still show which node failed and why, but
  not the data that led there.
- Blob storage is a second place that holds tenant data; backups must cover
  it, and the filesystem backend needs shared storage when workers run on
  several hosts.
