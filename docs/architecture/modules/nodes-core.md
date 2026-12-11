---
title: nodes/core module
status: current
summary: Built-in core nodes — manual trigger, no-op, set, merge, split out, aggregate, loop, stop and error, wait.
related_code:
  - internal/nodes/core
---

# nodes/core

## Responsibility

The built-in, dependency-free node types ([engine design §8](../../ENGINE.md)).
`core.All()` returns them for registration. Nodes that need expressions
(IF, Switch, Filter) follow with the expression step.

## Key files

- `core.go` — `manualTrigger`, `noop`, `set`, `merge`, `splitOut`, `aggregate`, `stopAndError`, `wait`.
- `loop.go` — `loop` (Loop Over Items).
- `core_test.go` — unit tests via `pkg/sdk/sdktest`.

## Interfaces / contracts

| Type | Parameters | Notes |
|---|---|---|
| `core.manualTrigger@1` | — | Emits the start input (the engine writes the trigger run's output directly). |
| `core.noop@1` | — | Passes items through. |
| `core.set@1` | `fields` (object, dot paths), `keepOtherFields` (default true) | Per item. |
| `core.merge@1` | — | Ports `input1`, `input2`; appends. `RunAlways`. |
| `core.splitOut@1` | `field` | Array field → one item per element. |
| `core.aggregate@1` | `field` (default `items`) | All items → one item `{field: [...]}`. `RunAlways`. |
| `core.loop@1` | `batchSize` (1), `maxIterations` (10000) | Ports in `main`, `continue`; out `loop`, `done`. State `{pending, collected}` between iterations. `RunAlways`. |
| `core.stopAndError@1` | `message` | Fails permanently. |
| `core.wait@1` | `seconds` (≤ 60) | In-process; durable waits come in slice 2. |

All core nodes are idempotent.

## Gotchas

- Loop state is persisted JSON: decode it with `sdk.DecodeJSON` (large IDs).
