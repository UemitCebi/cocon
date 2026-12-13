---
title: engine/planner module
status: current
summary: Pure scheduling function — given the compiled graph and persisted run state, decides which node runs to enqueue, skip, or whether the execution finishes.
related_code:
  - internal/engine/planner
---

# engine/planner

## Responsibility

`Plan(graph, state) → []Action` ([engine design §5.4](../../ENGINE.md)). It
decides *what happens next* and nothing else: no IO, no clock, no payloads,
deterministic. Workers call it inside the commit transaction while holding
the execution row lock, then persist the actions. Because it is stateless,
resuming after a crash is just calling it again on the persisted runs.

## Key files

Package `cocon.xebi.io/internal/engine/planner`.

- `planner.go` — `Plan`, run statuses, `State`, actions (`Enqueue`, `Skip`, `Finish`).
- `scope.go` — iteration scopes (`IterScope`, ordering).
- `planner_test.go` — an execution simulator (FIFO and LIFO worker order) plus scenario tests.

## Interfaces / contracts

- **Input:** for every existing node run its status, output item counts per port, and for Loop runs whether it emitted `done`. Plus the execution's cancel flag.
- **Enqueue** creates a run with input references (port, source run, source port, item count), grouped by input port and in connection order. Loop runs carry their 1-based `Iteration`; `Idempotent` (from the node type) tells the crash sweeper whether to requeue or interrupt.
- **Skip** records a dead-path run (no input items, run policy `AnyItems`). Skips are applied within the same `Plan` call, so a whole dead path is skipped at once.
- **Waiting** runs (durable waits, slice 2a) count as active: the execution is not finished while one waits, and the store marks it `waiting` when only waiting runs are left.
- **Finish** is returned only when no run is queued, running or waiting: `cancelled` if the execution was cancelled, `failed` if any run failed or was interrupted, else `succeeded`. If something can never run although nothing is active, it returns `failed` with a `Reason` — that indicates a bug or corrupted state, never success.
- After a failure or cancel, nothing new is enqueued; runs already queued or running may finish.
- **Triggers** are never enqueued by the planner (the execution starts with its trigger run). A trigger without a run counts as finished with zero items, so paths from other triggers are skipped.
- **Loops:** run `k` of loop `L` in scope `s` has key `(L, s/L#k)`. Run 1 consumes `main`; run `k+1` starts only after *every* body node in `s/L#k` finished (including side branches that do not lead back to `continue`) and consumes that iteration's `continue` items. The final run sets `LoopDone` and its `done` items feed the nodes after the loop.

## Gotchas

- Item counts, not payloads, drive decisions — keep `node_run_outputs.item_count` accurate.
- Determinism matters for debugging and tests: ties are broken by topological order, then definition order; scopes are ordered numerically (`L#2` before `L#10`).
