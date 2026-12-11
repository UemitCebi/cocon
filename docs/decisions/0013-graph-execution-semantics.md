---
title: 0013 Graph execution semantics
status: current
summary: Fan-in concatenates once, empty inputs skip nodes along dead paths, execution variables are immutable, interrupted non-idempotent nodes fail the execution.
---

# 0013. Graph execution semantics

- **Status:** accepted
- **Date:** 2026-12-11

## Context

Graph semantics are baked into every saved workflow. n8n runs a node once per arriving branch on fan-in, which confuses users. Mutable variables in parallel branches are nondeterministic.

## Decision

We will apply these rules (details: [engine design](../ENGINE.md) §4–§5):
- Multiple connections into one port: items are concatenated in connection order and the node runs once.
- Run policy `AnyItems` (default) skips nodes with zero input items; the skip propagates; `Always` nodes (Merge, Aggregate) run anyway.
- Execution variables are immutable during a run (set at start).
- A non-idempotent node interrupted by a crash fails the execution; users retry from that node.
- Defaults: node timeout 5 min, execution deadline 1 h, 16 MB per output port.

## Consequences

- Predictable, deterministic behaviour; differs from n8n in places, which an n8n importer must translate.
- No mutable shared state in slice 1; may be revisited with explicit semantics.

## Alternatives considered

- **n8n semantics** — familiar to n8n users, but known sources of confusion.
