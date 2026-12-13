---
title: subworkflow module
status: current
summary: Internal contract between the Execute Sub-Workflow node and the runner — Starter (on the output) schedules child executions committed with the run, Reader (on the input) returns their results; limits (100 children, depth 10) and the wake reason "children".
related_code:
  - internal/subworkflow
---

# subworkflow

## Responsibility

Lets the core Execute Sub-Workflow node ask the runner for child
executions and read their results, without putting sub-workflows into the
public node SDK ([ADR 0024](../../decisions/0024-workflow-plumbing.md)).
It holds only types and constants; the runner implements them and the
store persists children.

## Key files

Package `cocon.xebi.io/internal/subworkflow`.

- `subworkflow.go` — `Starter` (`StartChildren(workflowID, children [][]sdk.Item, wait) ([]string, error)`), `Reader` (`Children(ctx) ([]Result, error)`), `Result` (`ExecutionID`, `Status`, `Items`, `Error`), `MaxChildren` (100), `MaxDepth` (10), `WakeChildren` (resume reason), `TriggerType` (`core.workflowTrigger`).

## Interfaces / contracts

- `StartChildren` is called at most once per run and returns the children's execution IDs at once; the executions start only when the run commits, in the same transaction. With `wait` the run is suspended until the last child finished (no further `sdk.Suspend` needed).
- `Children` returns results in start order: the child's status, its last node's main output and, for failed children, the execution's or the failed node's error.
- Children run the published version of a workflow in the parent's project, starting at its single `core.workflowTrigger` node, one nesting level deeper; the runner checks this when the run commits and fails the run permanently otherwise.

## Gotchas

- Implemented only by the cocon runner: under `sdktest` the node gets `sdk.ErrUnsupported`.
