---
title: 0003 Postgres as the only stateful dependency
status: current
summary: Postgres is the single source of truth (state, queue, versions); Valkey, NATS and object storage are added only when a concrete feature needs them.
---

# 0003. Postgres as the only stateful dependency

- **Status:** accepted
- **Date:** 2026-12-11

## Context

Typical stacks add Redis/Valkey for queues and caches and a message broker for events. Every stateful component raises operating cost, which hurts self-hosting. Expected load is a few thousand executions per month.

## Decision

We will use PostgreSQL as the only stateful dependency in early slices: definitions, versions, executions, node outputs, the job queue, RBAC data and (later) embeddings via pgvector. NATS JetStream, Valkey and S3-compatible object storage are introduced only when a concrete feature requires them, behind internal interfaces (`EventBus`, `BlobStore`, cache) prepared now. If a key-value store is added, prefer Valkey (BSD) over Dragonfly (BSL).

## Consequences

- Queue entries and state change in the same transaction: no dual-write inconsistencies.
- Self-hosting is `cocon` + Postgres.
- Postgres becomes the scaling bottleneck at very high volume; mitigations are partitioning, payload offload and retention, and NATS later for fan-out.

## Alternatives considered

- **Postgres + Valkey + NATS from day one** — no feature in slices 1–2 needs them.
