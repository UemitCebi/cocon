---
title: Engine benchmarks
status: current
summary: Reproduce deployed throughput and latency over HTTPS, or measure node overhead and claim throughput in the engine.
related_code:
  - test/launchbench
  - internal/engine/runner/bench_test.go
---

# Engine benchmarks

## Deployed throughput and latency

Run `task bench:launch` from the checkout on an idle machine with Git, Go,
Task, Bash, OpenSSL, jq and Docker Compose v2.24.4+ (for `!override`).
The task builds the server image and Go client locally. It starts the
[production bundle](../../deploy/compose/compose.yaml) with one worker,
then repeats with two workers on a fresh database. Each worker has 16 slots.
Caddy publishes HTTPS on a random loopback port. The client trusts the
temporary local CA and uses a bootstrapped owner token. No provider account,
existing installation or fixed host port is needed. The task tears down its
own containers, volumes, temporary image tag and secrets on exit.

Each stack runs these workflows in order, with one synthetic input
`{"n":1}` per execution. Counts exclude the manual trigger, which supplies
input at submission.

| Workload | Worker nodes | Shape |
|---|---:|---|
| minimal | 1 | Single no-op |
| chain | 10 | Sequential no-ops |
| fanout | 8 | Independent no-ops after the trigger |

For each workload, 32 clients run a warm-up of 32 executions followed by
three rounds of 300 each. Each client submits again after observing the
previous result. This closed-loop load includes HTTPS, API work, queueing,
checkpoints and status reads. It measures the whole stack at this load.
Use the minimal one-worker result for the [SPEC §13](../SPEC.md) target
of 50 executions/s. These timings cannot isolate overhead excluding
checkpoint work.

The task prints the path to `dist/launch-*.json`. Compare runs with similar
CPU, Docker resources, image versions and Postgres settings. The report
includes the Git revision and dirty flag, warm-up, individual rounds and
the median of each metric across three successful rounds.

- Throughput divides verified successful executions and their successful
  worker nodes by round wall time, including the final drain.
- Submission latency ends when the start response has been decoded.
  Completion latency starts at the same instant as submission and ends
  when the client observes success and verifies the node count. The first
  read is immediate. Each running response adds a 10 ms wait before the
  next read, so polling and API contention affect this measurement.
- Latencies use nearest-rank p50, p95 and p99 in milliseconds. Submission
  includes accepted starts, completion includes successes. A 30 s deadline
  covers both. Timeouts and other errors are counted separately. A failed
  warm-up or round stops the benchmark after that batch, records partial
  results and exits nonzero. There is no speed gate.

## Engine-only measurements

`task bench` runs the benchmarks in `internal/engine/runner/bench_test.go`
against Postgres 18 in a testcontainer (3 rounds of 300 executions each).
Executions are queued first; only processing is timed (workers start with the
timer). They are not gated in CI: runner hardware varies too much.

| Benchmark | What it measures |
|---|---|
| `BenchmarkNodeOverhead` | One worker, one slot, a chain of 10 no-op nodes: the engine's cost per node run (claim, load context, execute, commit outputs, plan the successor, wake-up). |
| `BenchmarkClaimThroughput/workers=N` | N workers × 4 slots, executions that fan out to 8 independent no-op nodes: node runs per second. |

### Baseline

2026-12-12, Apple M4 Pro (14 cores), Docker Desktop 28 (14 CPUs), Postgres
18 (`postgres:18-alpine`, default settings), Go 1.27; medians of 3 runs.

| Benchmark | node runs/s | µs per node run |
|---|---:|---:|
| NodeOverhead (1 slot, chain) | 308 | 3,241 |
| ClaimThroughput, 1 worker | 820 | 1,219 |
| ClaimThroughput, 2 workers | 1,144 | 874 |
| ClaimThroughput, 4 workers | 1,530 | 654 |
| ClaimThroughput, 8 workers | 1,853 | 540 |

### Findings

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
