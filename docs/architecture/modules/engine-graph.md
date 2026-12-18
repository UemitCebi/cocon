---
title: engine/graph module
status: current
summary: Compiles a workflow definition into an immutable graph — topological order, fan-in order, loop bodies and scopes, graph validation.
related_code:
  - internal/engine/graph
---

# engine/graph

## Responsibility

Turns a `workflow.Definition` into a compiled, immutable `Graph`
([engine design §4](../../ENGINE.md)) that the planner and workers use. It
runs structural validation first, then graph rules. It does not execute
anything and has no IO, so the result can be cached by version ID.

## Key files

Package `cocon.xebi.io/internal/engine/graph`.

- `graph.go` — `Compile`, `Graph`, `Node`, `Edge`.

## Interfaces / contracts

- `Graph.Nodes` is in deterministic topological order over forward edges; ties are broken by node id, so the order of the `nodes` array does not affect execution ([ADR 0022](../../decisions/0022-one-way-doors.md)). `Compile` does not compute version ids. `Node.Order` is the index.
- `Node.In[port]` / `Node.Out[port]` list edges in definition connection order — this is the fan-in concatenation order ([ADR 0013](../../decisions/0013-graph-execution-semantics.md)).
- `Graph.Settings` carries the workflow settings; `Node.Params` holds the compiled parameters ([expression](expression.md), compiled once per version with the workflow time zone). `Node.Refs` are the nodes its expressions read through `nodes["<id>"]` ([ADR 0045](../../decisions/0045-crystallization.md) step 0); `nodeRefs` rejects unknown IDs, the node itself, Loop nodes, nodes inside a loop the referencing node is outside of, and nodes that are not upstream over forward edges (code `expression`).
- `Node.RunAlways` combines the type's run policy, the node's `alwaysRun` setting and Loop nodes (always run); `Node.Depth` is the number of enclosing loops (used to resolve scopes); `Node.Idempotent` comes from the node type.
- Edges into a Loop node's `continue` port are back-edges (`Edge.Back`); every other cycle is an error.
- **Loop body** = all nodes reachable over forward edges from the loop's `loop` port. `Node.Loop` is the innermost enclosing loop (its iteration scope); `Loop.Body` lists the body in topological order.
- Errors: cycles without a Loop; a node in a loop body that is also after the loop's `done`; loop bodies that overlap without nesting; a back-edge that does not come from the loop's own scope (nested loops are left via their `done` output).
- Warnings: nodes unreachable from any trigger; a loop with nothing on `loop` or no back-edge.
- Failure returns `*workflow.ValidationError` with all issues; success carries warnings in `Graph.Warnings`.

## Gotchas

- Nodes reachable from a body node are part of the body (they run per iteration). To run something once after the loop, connect it to `done`.
