---
title: nodes/core module
status: current
summary: Built-in core nodes — manual and schedule trigger, no-op, set, merge, split out, aggregate, loop, stop and error, wait.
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

- `core.go` — `manualTrigger`, `noop`, `set`, `merge`, `splitOut`, `aggregate`, `stopAndError`, `wait`.
- `loop.go` — `loop` (Loop Over Items).
- `flow.go` — `if`, `filter`, `switch`.
- `core_test.go` — unit tests via `pkg/sdk/sdktest`.

## Interfaces / contracts

| Type | Parameters | Notes |
|---|---|---|
| `core.manualTrigger@1` | — | Emits the start input (the engine writes the trigger run's output directly). |
| `core.scheduleTrigger@1` | `cron` or `interval` (≥ 1m), `overlap` (`skip`) | Started by the scheduler role while the workflow is active, in `settings.timezone` ([trigger](trigger.md)); item `scheduledAt`, `firedAt`, `timezone`. Never executed. |
| `core.noop@1` | — | Passes items through. |
| `core.set@1` | `fields` (object, dot paths), `keepOtherFields` (default true) | Per item. |
| `core.merge@1` | — | Ports `input1`, `input2`; appends. `RunAlways`. |
| `core.splitOut@1` | `field` | Array field → one item per element. |
| `core.aggregate@1` | `field` (default `items`) | All items → one item `{field: [...]}`. `RunAlways`. |
| `core.loop@1` | `batchSize` (1), `maxIterations` (10000) | Ports in `main`, `continue`; out `loop`, `done`. State `{pending, collected}` between iterations. `RunAlways`. |
| `core.if@1` | `condition` (boolean) | Outputs `true`, `false`; `continue` errors go to `false`. |
| `core.filter@1` | `condition` (boolean) | Outputs `main`, `discarded`; `continue` errors go to `discarded`. |
| `core.switch@1` | `rules` `[{output, condition}]`, `allMatching` (false) | One output per rule (names are literals) plus `fallback`; first match wins unless `allMatching`. |
| `core.stopAndError@1` | `message` | Fails permanently. |
| `core.wait@1` | `seconds` (≤ 60) | In-process; durable waits come in slice 2a. |

The webhook trigger and Respond to Webhook node live in [nodes/webhook](nodes-webhook.md).

All core nodes are idempotent.

## Gotchas

- Loop state is persisted JSON: decode it with `sdk.DecodeJSON` (large IDs). Lineage is stripped before saving state: it is only valid in the run that read the item, so only items read in the current run carry it.
- Node-level params (`batchSize`, `maxIterations`, Aggregate `field`, Switch `allMatching`, Wait `seconds`) use `NodeParamInto`: expressions there see no item. Stop and Error evaluates `message` for its first input item. Every type declares a `Mode` (`perItem` for Set, If, Filter, Switch, Split Out; `batch` for the rest).
- Conditions are strict booleans ([ADR 0016](../../decisions/0016-expression-semantics.md)); a string `"true"` is an error.
