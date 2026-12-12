---
title: Engine benchmarks
status: current
summary: How to run the engine benchmarks (node overhead, claim throughput with N workers) and the recorded baseline with its bottlenecks.
---

# Engine benchmarks

`task bench` runs the benchmarks in `internal/engine/runner/bench_test.go`
against Postgres 18 in a testcontainer (3 rounds of 300 executions each).
Executions are queued first; only processing is timed (workers start with the
timer). They are not gated in CI: runner hardware varies too much.

| Benchmark | What it measures |
|---|---|
| `BenchmarkNodeOverhead` | One worker, one slot, a chain of 10 no-op nodes: the engine's cost per node run (claim, load context, execute, commit outputs, plan the successor, wake-up). |
| `BenchmarkClaimThroughput/workers=N` | N workers × 4 slots, executions that fan out to 8 independent no-op nodes: node runs per second. |

## Baseline

2026-12-12, Apple M4 Pro (14 cores), Docker Desktop 28 (14 CPUs), Postgres
18 (`postgres:18-alpine`, default settings), Go 1.27; medians of 3 runs.

| Benchmark | node runs/s | µs per node run |
|---|---:|---:|
| NodeOverhead (1 slot, chain) | 308 | 3,241 |
| ClaimThroughput, 1 worker | 820 | 1,219 |
| ClaimThroughput, 2 workers | 1,144 | 874 |
| ClaimThroughput, 4 workers | 1,530 | 654 |
| ClaimThroughput, 8 workers | 1,853 | 540 |

## Findings

- **Fixed while recording the baseline:** the queries that join
  `node_run_outputs` used `coalesce(output_source, id)`. Under RLS Postgres
  cannot use such a condition for an index lookup, so every commit scanned all
  outputs while holding the execution lock (12 ms with only 2,700 outputs,
  growing with the table). With `id OR output_source` the lookup uses the
  primary key: throughput with 8 workers went from 327 to 1,853 node runs/s,
  and more workers help again. `TestOutputQueriesUseIndexes` keeps it so.
- **Round trips dominate the cost per node run:** about 20 statements in 3
  transactions per run (claim; load run context; commit with execution lock,
  outputs, planning). At ~0.14 ms per round trip to Docker Desktop this is
  ~3 ms of a chain's 3.2 ms. Candidates: send `BEGIN` + `set_config` + first
  query as one batch, and load the run context in one query.
- **Wide fan-outs serialize on the execution lock** (ADR 0014): the 8 runs of
  one execution commit one after another. Scaling beyond 8 workers on a single
  wide execution needs a cheaper commit, not more workers.
