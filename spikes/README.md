---
title: Spikes
status: current
summary: Throwaway experiments that settle technical decisions; results are recorded as ADRs.
related_code:
  - spikes/sandbox
---

# Spikes

Time-boxed experiments. The code is **reference only**: not production code, not
imported by cocon, and may be deleted. Each spike lives in its own Go module so
its dependencies do not enter the main `go.mod`. Outcomes are recorded as ADRs.

| Spike | Question | Outcome |
|---|---|---|
| [`sandbox/`](sandbox/) | Code node engine: goja vs QuickJS-WASM (fastschema/qjs) vs modernc.org/quickjs | [ADR 0015](../docs/decisions/0015-code-node-modernc-quickjs.md): modernc.org/quickjs |

Run a spike's tests from its directory, e.g. `cd spikes/sandbox && go test -v .`
(`-short` skips the large-allocation tests) and `go test -run '^$' -bench .`.
