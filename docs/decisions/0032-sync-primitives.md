---
title: 0032 Sync primitives — workflow state and HTTP pagination
status: current
summary: Workflows keep a small JSON state across executions (for watermarks), read in expressions as state.<key> (a snapshot taken when the execution starts) and changed by the core.setState node (set, max, min). Changes are saved only when the execution succeeds, and only if no other execution saved state in between (otherwise the execution fails with state_conflict), so a watermark never skips data and never moves back. Test executions never save state; fixtures seed it and assert on it. The HTTP Request node follows pagination (Link header, next URL, cursor, page, offset) and then emits one item per record. Polling triggers are schedules plus state; deduplication waits for the first connector that needs it.
---

# 0032. Sync primitives — workflow state and HTTP pagination

- **Status:** accepted
- **Date:** 2026-12-14

## Context

Slice 4 makes glue work, the main workload ([ADR 0026](0026-positioning.md)),
possible. Its acceptance test is a reference job built by an agent: sync the
issues of a public GitHub repository into Postgres every 15 minutes, fetching
only issues changed since the last successful run.

Two things are missing. A workflow cannot remember anything between
executions, so it has nowhere to keep a watermark. And the HTTP Request node
sends one request per item; it cannot follow pages (only declarative nodes
can, [ADR 0025](0025-declarative-nodes.md)). Schedules
([ADR 0023](0023-triggers-and-durable-waits.md)) and Postgres upserts
already exist.

The hard part is the watermark's correctness. It may only move forward when
everything before it has been stored; otherwise a failed run skips data
forever. n8n's `staticData` saves on success but is a free-form object with
no protection against concurrent runs.

## Decision

**Workflow state.** Each workflow has one JSON object of state: up to 100
keys (`[A-Za-z_][A-Za-z0-9_]*`, at most 64 characters), at most 64 KiB in
total. It belongs to the workflow, not to a version, so publishing keeps it.

- **Reading:** expressions see `state`, a snapshot taken when the execution
  starts (`state.since`). Every node of an execution sees the same
  snapshot; writes of earlier nodes are not visible.
- **Writing:** the `core.setState@1` node (batch, idempotent) stages changes
  and passes its items through unchanged. Its parameters `set`, `max` and
  `min` map keys to values, evaluated per item:
  - `set`: the value of the last item;
  - `max` / `min`: the greatest or smallest value over all items and the
    snapshot. Numbers compare as numbers, RFC 3339 timestamps as times,
    other strings as text; mixed kinds fail the node.

  A key set to `null` is removed. With no input items the node is skipped
  and nothing changes ([ADR 0013](0013-graph-execution-semantics.md)).
- **Saving:** staged changes are stored with the node run and saved in the
  transaction that finishes the execution, only if it **succeeded**. They
  are applied in the order the runs finished. Saving is a compare-and-set
  on a state version taken with the snapshot: if another execution saved
  state in between, nothing is saved and the execution **fails** with code
  `state_conflict` (its error workflow runs). The same happens with
  `state_too_large`. A failed or cancelled execution saves nothing.
- **Retries:** a retry from a node carries the kept runs' staged changes
  over and takes a fresh snapshot.
- **Record:** an execution that saved state stores the resulting state
  (`state_after`), so you can see which run moved a watermark.
- **Tests:** test executions ([ADR 0028](0028-test-fixtures.md)) never save
  state. A fixture's `state` is the snapshot (default empty), and
  `expect.state` asserts on the state the run would save (subset match).
- **API:** `GET /v1/projects/{project}/workflows/{workflow}/state` (needs
  `workflow:read`, so also agents) and `PUT` to replace it, for example to
  reset a watermark (needs `workflow:publish`, so people only: it changes
  what a published workflow does). The MCP tool `get_workflow_state` reads
  it.

**HTTP pagination.** `http.request@1` gets a `pagination` parameter with
`mode`:

| mode | next request |
|---|---|
| `linkHeader` | the `rel="next"` URL of the `Link` header (GitHub) |
| `nextUrl` | the URL at `nextPath` in the body (Microsoft Graph, many REST APIs) |
| `cursor` | the token at `cursorPath` sent as query parameter `param` |
| `page` | query parameter `param` counting up from `start` (default 1) |
| `offset` | query parameter `param` advancing by the records received, from `start` (default 0) |

Records are taken from `itemsPath` in each page's body (empty: the body
must be an array). Paging stops when there is no next link, URL or cursor,
when a page has no records, when a page has fewer than `pageSize` records
(page and offset, if set), or after `maxPages` (default 100, at most 1000).
With pagination the node emits **one item per record** (non-objects as
`{"value": …}`) instead of one response item, up to 50,000 records per
input item. Next URLs must stay on the first request's scheme and host,
because credentials are sent with every page.

**Polling triggers and deduplication.** A polling trigger is a schedule plus
state; there is no separate trigger type. Deduplication (a node that skips
items already seen) is deferred to the first connector that needs it (IMAP,
RSS); the reference job upserts, which is idempotent.

## Consequences

- An incremental sync is: schedule → HTTP Request with `since =
  state.since` and pagination → Postgres upsert → `core.setState` with
  `max: {since: json.updated_at}`. A run that fails part-way is repeated in
  full by the next run, which is harmless for upserts.
- The watermark never skips data (only successful runs save) and never moves
  back (compare-and-set; `max` includes the snapshot).
- Two overlapping executions that both write state cannot both save; the
  later one fails visibly. The schedule default (skip on overlap) avoids
  this in practice. An execution that waits for days (approval) is more
  likely to conflict.
- Writes of an earlier node are invisible to later nodes of the same
  execution (snapshot reads). This keeps reads deterministic and retries
  simple.
- State is small by design. Large sets (all IDs seen) need their own
  storage, which comes with deduplication.
- The pagination output shape differs from a single request's. Agents see
  it in the node's description and the authoring guide.

## Alternatives considered

- **Save state immediately when the node runs.** Simpler, but a later
  failure (the upsert) would leave the watermark ahead of the stored data:
  silent data loss. Rejected.
- **Last writer wins on save.** An older, slow execution could move the
  watermark back or overwrite a newer one. Rejected for compare-and-set.
- **State in the expression context of the execution's own writes (read
  your writes).** Makes results depend on node order and complicates
  retries. Rejected for snapshot reads.
- **Free-form state object like n8n `staticData`, written from the Code
  node.** No limits, no conflict handling, invisible to the definition.
  Rejected; the Code node can still compute a value that `setState` stores.
- **A separate polling trigger type.** Adds a trigger kind that is a
  schedule plus state. Rejected.
- **Pagination as a separate node.** Would need loops over HTTP requests in
  the graph; agents and people expect it on the request. Rejected.

## Implementation notes

- Migration `00024_workflow_state.sql`: table `workflow_state` (RLS),
  `executions.state`, `state_version`, `state_after`, `node_runs.state_writes`.
- Snapshot in `store.startExecution` and `RetryExecution`; save in
  `applyActions` on `planner.Finish` (`commitState`); `CopyNodeRuns` copies
  `state_writes`.
- Node access through `internal/wfstate` (like `internal/subworkflow`): the
  run input implements `wfstate.Reader`, the output `wfstate.Writer`.
  Staged values are redacted like outputs.
