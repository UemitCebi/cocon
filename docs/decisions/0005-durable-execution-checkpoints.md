---
title: 0005 Durable execution via per-node checkpoints
status: current
summary: Each completed node run and its outputs are persisted in the same transaction that schedules successors; crashed work is resumed from the last checkpoint.
---

# 0005. Durable execution via per-node checkpoints

- **Status:** accepted
- **Date:** 2026-12-11

## Context

Workflows must survive worker crashes and support retry from a failed node, long waits and approvals. Code-based durable execution engines (Temporal, Restate) replay user code; in cocon the workflow graph is data interpreted deterministically by the engine.

## Decision

We will persist state at node boundaries: a node run's result and outputs are committed in the same transaction that lets a pure planner (`Plan(graph, state) → actions`) enqueue the next ready node runs. Work is claimed with leases and fencing tokens; expired leases are requeued for idempotent nodes and marked `interrupted` for non-idempotent ones. The engine sits behind an `Executor` interface. The queue implementation (own `node_runs` table vs. River vs. DBOS Transact) is chosen by a separate ADR after the slice 0 spike ([ADR 0014](0014-job-queue-implementation.md)). Details: [engine design](../ENGINE.md) §5.

## Consequences

- Full durability for graph workflows without an extra cluster.
- Side effects are at-least-once; nodes declare idempotency and receive a stable idempotency key.
- One DB write per node run (negligible at current scale; mitigated by offload and retention later).
- Progress inside a long node is not durable; chunked processing and per-iteration loop checkpoints address this.

## Alternatives considered

- **Temporal / Restate** — robust, but an extra cluster and a programming model that would dictate the architecture, with little extra value for graph workflows.
- **In-memory execution, persist at the end** — loses runs on crash.
