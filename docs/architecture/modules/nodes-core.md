---
title: nodes/core module
status: current
summary: Built-in core nodes — manual, schedule, error and sub-workflow trigger, execute sub-workflow, wait and approval, no-op, set, merge, split out, aggregate, loop, stop and error, wait, set workflow state.
related_code:
  - internal/nodes/core
---

# nodes/core

## Responsibility

The built-in, dependency-free node types ([engine design §8](../../ENGINE.md)).
`core.All()` returns them for registration. Nodes that need expressions
(IF, Switch, Filter) live in `flow.go`.

## Key files

Package `cocon.xebi.io/internal/nodes/core`.

- `core.go` — `manualTrigger`, `scheduleTrigger`, `errorTrigger`, `noop`, `set`, `merge`, `splitOut`, `aggregate`, `stopAndError`.
- `subworkflow.go` — `workflowTrigger`, `executeWorkflow` (through the internal [subworkflow](subworkflow.md) contract).
- Pass-through nodes (No-Op, Merge, Set, Wait, Respond to Webhook) keep the items' binary data; Execute Sub-Workflow hands it to the children and back.
- `wait.go` — `wait`, `approval` (durable waits through `sdk.Suspend` / `sdk.Resumed`).
- `loop.go` — `loop` (Loop Over Items).
- `flow.go` — `if`, `filter`, `switch`.
- `core_test.go` — unit tests via `pkg/sdk/sdktest`.

## Interfaces / contracts

| Type | Parameters | Notes |
|---|---|---|
| `core.manualTrigger@1` | — | Emits the start input (the engine writes the trigger run's output directly). |
| `core.workflowTrigger@1` | — | Where a sub-workflow starts; its items are those the calling node passed. Created by the engine, never executed. |
| `core.executeWorkflow@1` | `workflowId` (same project, published), `mode` (`once` \| `perItem`), `wait` (`true`) | Runs the workflow once with all items or once per item (≤ 100 children). With `wait` the run suspends durably and emits the children's last node's main output (lineage per item in `perItem`); a failed or cancelled child fails the node. Without `wait` emits `{executionId}` per child. Nesting deeper than 10 fails. |
| `core.errorTrigger@1` | — | Started by the scheduler role when a workflow naming this one in `settings.errorWorkflow` fails ([ADR 0024](../../decisions/0024-workflow-plumbing.md)); item `execution` (`id`, `workflowId`, `versionId`, `mode`, `error`, `lastNodeExecuted`, `url`) and `workflow` (`id`, `name`). Never executed. |
| `core.scheduleTrigger@1` | `cron` or `interval` (≥ 1m), `overlap` (`skip`) | Started by the scheduler role while the workflow is active, in `settings.timezone` ([trigger](trigger.md)); item `scheduledAt`, `firedAt`, `timezone`. Never executed. |
| `core.noop@1` | — | Passes items through. |
| `core.set@1` | `fields` (object, dot paths), `keepOtherFields` (default true) | Per item. A field that is a single expression keeps its type (arrays and objects too); both parameters carry descriptions for agents. |
| `core.merge@1` | — | Ports `input1`, `input2`; appends. `RunAlways`. |
| `core.splitOut@1` | `field`, `binaryFromField` | Array field → one item per element. Items keep the input item's binary data; with `binaryFromField` each gets only the file its element names (e.g. `field` of `imap.read` attachments), as `data`, and an unknown name is a permanent error ([ADR 0043](../../decisions/0043-split-out-binary.md)). |
| `core.aggregate@1` | `field` (default `items`) | All items → one item `{field: [...]}`. `RunAlways`. |
| `core.loop@1` | `batchSize` (1), `maxIterations` (10000) | Ports in `main`, `continue`; out `loop`, `done`. State `{pending, collected}` between iterations. `RunAlways`. |
| `core.if@1` | `condition` (boolean) | Outputs `true`, `false`; `continue` errors go to `false`. |
| `core.filter@1` | `condition` (boolean) | Outputs `main`, `discarded`; `continue` errors go to `discarded`. |
| `core.switch@1` | `rules` `[{output, condition}]`, `allMatching` (false) | One output per rule (names are literals) plus `fallback`; first match wins unless `allMatching`. |
| `core.stopAndError@1` | `message` | Fails permanently. |
| `core.wait@1` | `mode` (`duration` \| `until` \| `resume`), `seconds` (≤ 366 days), `until` (RFC 3339), `timeout` (Go duration, mode resume) | Up to `InlineWait` (5 s) in-process, longer waits suspend the run durably ([ADR 0023](../../decisions/0023-triggers-and-durable-waits.md)). Mode resume emits one item `{reason, data, by, at}` (reason `resumed` or `timeout`). |
| `core.setState@1` | `set`, `max`, `min` (objects: state key → value, per item) | Stages workflow state changes, saved only when the execution succeeds ([ADR 0032](../../decisions/0032-sync-primitives.md), [wfstate](wfstate.md)): `set` keeps the last item's value, `max`/`min` the greatest/smallest over all items and the snapshot (unchanged values are not written); `null` removes a key; a key may appear in only one of them. Items pass through. Batch, idempotent, category transform (fixtures need not pin it). |
| `core.dedupe@1` | `key` (per item: string or number), `scope`, `ttlDays` (default 90) | Passes on only the first item of each key the workflow has not seen in earlier executions ([ADR 0040](../../decisions/0040-deduplication.md), [wfstate](wfstate.md)); keys are saved as hashes when the execution succeeds and expire after `ttlDays`; test executions see and save none; null/empty keys fail the node; at most 10,000 keys per run. Batch, idempotent, category transform. |
| `core.approval@1` | `timeout` (Go duration; empty: forever) | Suspends until resumed; one item `{approved, comment, by, at}` on `approved` if the resume data has `approved: true`, else on `rejected`; a timeout goes to `rejected` with `timedOut: true`. |

The webhook trigger and Respond to Webhook node live in [nodes/webhook](nodes-webhook.md).

All core nodes are idempotent.

## Gotchas

- Loop state is persisted JSON: decode it with `sdk.DecodeJSON` (large IDs). Lineage is stripped before saving state: it is only valid in the run that read the item, so only items read in the current run carry it.
- Node-level params (`batchSize`, `maxIterations`, Aggregate `field`, Switch `allMatching`, Wait `seconds`) use `NodeParamInto`: expressions there see no item. Stop and Error evaluates `message` for its first input item. Every type declares a `Mode` (`perItem` for Set, If, Filter, Switch, Split Out; `batch` for the rest).
- Conditions are strict booleans ([ADR 0016](../../decisions/0016-expression-semantics.md)); a string `"true"` is an error.
