---
title: 0014 Job queue on the node_runs table
status: current
summary: The engine uses its own Postgres queue on the node_runs table (SKIP LOCKED claim, lease fencing, execution row lock, LISTEN/NOTIFY), not River or DBOS.
related_code:
  - spikes/queue
---

# 0014. Job queue on the node_runs table

- **Status:** accepted; the `BYPASSRLS` function owner is superseded by [ADR 0047](0047-rls-role-policies.md) (role policies)
- **Date:** 2026-12-11

## Context

[ADR 0005](0005-durable-execution-checkpoints.md) settled durable execution via
per-node checkpoints but left the queue implementation to a slice 0 spike. Candidates:

- **(a) Own queue** on the `node_runs` table, as designed in [engine design](../ENGINE.md) §5.
- **(b) River** (`github.com/riverqueue/river` v0.51.2, MPL-2.0).
- **(c) DBOS Transact for Go** (`github.com/dbos-inc/dbos-transact-golang` v1.10.0, MIT).

Requirements: queue state and node-run state change in one transaction; per-tenant
fairness (ADR 0004); low enqueue→start latency; no commercial dependency for core features.

The prototype of (a) and the River comparison are in `spikes/queue/` (throwaway code,
see `spikes/README.md`).

### Measurements

Machine: Apple M4 Pro (14 cores, 24 GB), Postgres 18-alpine in Docker Desktop
(testcontainers), `fsync` on, one worker process. Workload: 2,000 executions × 5-node
chain = 10,000 node runs across 10 tenants. Each completion runs the planner and
enqueues the successor in the same transaction. No payloads are stored.

| Concurrency | Own queue (node runs/s) | River, same chain pattern (jobs/s) |
|---|---|---|
| 1 | 417 | 190 |
| 4 | 1,342 | 761 |
| 16 | 2,042 | 2,621 |

Enqueue→start latency of the own queue on an idle worker (50 samples):

| Wake-up | p50 | p95 | max |
|---|---|---|---|
| LISTEN/NOTIFY + 1 s poll fallback | 1.9 ms | 2.6 ms | 12.5 ms |
| Poll only (1 s) | 502 ms | 924 ms | 994 ms |

That's about 400 five-node executions per second on a single worker, several orders
of magnitude above the expected load (a few thousand per month) and the SPEC §13
target of 50 executions per second.

### Correctness checks (all pass, `go test` in `spikes/queue`)

- 10,000 node runs, 1/4/16 concurrent slots: every node run executed exactly once.
- **Fencing:** a worker whose lease expired and was reclaimed gets `ErrLeaseLost` on
  commit; its stale commit schedules nothing.
- **Lease recovery:** the sweeper requeues expired runs (`crash_attempt + 1`), and another
  worker finishes the execution.
- **Fan-in:** two branches completing concurrently schedule the Merge exactly once
  (200/200). **Without the execution row lock, 198 of 200 executions never scheduled
  the Merge**: under READ COMMITTED each branch sees the other still `running`. The lock
  is mandatory, not an optimisation.
- **RLS after claim:** committing under the wrong tenant fails (row invisible). Without
  tenant context, the app role sees no rows.

### Library review (from source and docs)

- **River:** the OSS version only has a per-client `MaxWorkers`. Global limits and
  partitioned concurrency limits (e.g. per tenant) are
  [River Pro](https://riverqueue.com/docs/pro/concurrency-limits), a commercial product,
  as are workflows, sequences, the dead-letter queue and durable periodic jobs. River keeps
  jobs in its own `river_job` table, so each node run would exist twice (job + `node_runs`).
  Transactional insert/complete (`InsertTx`, `JobCompleteTx`) avoids inconsistency, but
  not the duplication. River's table carries no `tenant_id`, so it is outside RLS.
- **DBOS:** MIT. The OSS version has global, per-worker and **per-partition** concurrency
  and rate limits (`WithPartitionConcurrency`, `WithQueuePartitionKey`), which fit
  per-tenant fairness. But:
  - Its programming model is durable *workflow functions with steps*, recorded in its own
    system schema. Mapping one node run to a DBOS workflow duplicates our state model, and
    our planner would sit inside someone else's recovery semantics.
  - Queues are polled (default base interval 1 s, adaptive up to 120 s). LISTEN is used
    only for workflow messaging.
  - Conductor, sharding, suspend mode and auto-upgrade are commercial
    (`go.dbos.dev/dbos-enterprise-go`).
  - Its system tables are outside our RLS model.

## Decision

We will implement the job queue ourselves on the `node_runs` table, as specified in
[engine design](../ENGINE.md) §5:

- Claim through a `SECURITY DEFINER` function using a CTE with
  `FOR UPDATE SKIP LOCKED`, which issues a new `lease_token` per claim.
- Commit in one tenant-scoped transaction: lock the execution row
  (`SELECT … FOR UPDATE`), fenced update (`WHERE lease_token = $token`), store outputs,
  planner inserts successors.
- Wake workers through a statement-level `AFTER INSERT` trigger that calls `pg_notify`,
  plus a poll fallback.
- A sweeper requeues expired leases (or marks them `interrupted` for non-idempotent nodes).
- Per-tenant fairness is added to the claim function (slice 1: cap per tenant).

River and DBOS are not used.

## Consequences

- One row is both the queue entry and the durable state. There are no dual writes and no
  second schema, and RLS covers everything after the claim.
- Throughput and latency are sufficient by a wide margin. Batch claiming and LISTEN/NOTIFY
  are already in place.
- We own the queue code: retries/backoff, sweeper, fairness, observability (queue depth
  and age) and partition/retention of `node_runs`. That's roughly a few hundred lines.
  They need the chaos tests from engine design §11.
- **Security requirement:** with `FORCE ROW LEVEL SECURITY`, the owner of the claim and
  sweeper functions must be a superuser or have `BYPASSRLS`. Otherwise the functions see
  no rows. In production, a dedicated non-login role with `BYPASSRLS` owns *only* these
  functions. The app role stays `NOBYPASSRLS`.
- River's single-slot throughput is lower in this test mainly because of its fetch loop
  and asynchronous completer design. At 16 slots it is faster. We do not need its extra
  features in slice 1.
- If per-tenant fairness or scale ever outgrow this design, revisit DBOS partitioned queues
  or NATS (ADR 0003), not River OSS.

## Alternatives considered

- **River OSS:** mature, but per-tenant concurrency limits require River Pro, and jobs
  duplicate `node_runs`.
- **River Pro:** commercial dependency for a core feature. That conflicts with keeping
  licensing options open (SPEC §3).
- **DBOS Transact:** good per-partition limits in OSS, but a competing state model, a
  polling queue and tables outside RLS.

## Notes

- 2026-12-11: spike module moved to `github.com/UemitCebi/cocon/spikes/…` (module path change, PR #6). No change to the decision or the measurements.
- 2026-12-12: module path changed to the vanity path `cocon.xebi.io` (spikes: `cocon.xebi.io/spikes/…`). No change to the decision.
