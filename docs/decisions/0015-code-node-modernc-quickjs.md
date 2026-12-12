---
title: 0015 Code node runs on modernc.org/quickjs
status: current
summary: The JavaScript Code node uses modernc.org/quickjs (QuickJS transpiled to pure Go) with a fresh VM per invocation; QuickJS-WASM (fastschema/qjs) and goja were rejected after the slice 0 spike.
---

# 0015. Code node runs on modernc.org/quickjs

- **Status:** accepted (supersedes [ADR 0008](0008-code-node-sandbox.md))
- **Date:** 2026-12-11

## Context

[ADR 0008](0008-code-node-sandbox.md) chose a sandboxed JavaScript Code node
(no npm, 64 MB / 5 s defaults) and preferred QuickJS compiled to WASM in
wazero, pending a spike. The spike (`spikes/sandbox/`, see
[spikes README](../../spikes/README.md)) implemented the ENGINE.md §7.2
contract on three engines and tested them for safety and speed:

- **goja** (`github.com/dop251/goja`, pure Go JS interpreter, MIT, active)
- **qjs** (`github.com/fastschema/qjs` v0.0.6, QuickJS-NG as WASM on wazero, BSD-3, last release 2025-10)
- **modernc** (`modernc.org/quickjs` v0.28.0, Bellard's QuickJS 2026-06-04 transpiled from C to pure Go, no cgo/WASM, BSD-3, released 2026-12)

### Results

Measured on an Apple M4 Pro (darwin/arm64, 14 cores), Go 1.26/1.27 toolchain.
All three run the same JS harness: input passed as JSON, `items` and `$vars`
in, `console.log` captured, items out.

| | goja | qjs (WASM) | modernc |
|---|---|---|---|
| Memory limit (64 MB): many small objects | **not enforced** (heap grew to 512 MB until an external watchdog stopped it) | enforced, after 6.9 s | enforced, 0.2 s |
| Memory limit: 256 × 1 MB typed arrays / strings | not enforced | **not enforced** (256 MB allocated; a 1 GB variant pushed the process to 3.9 GB) | enforced (6 ms / 0.1 s) |
| Timeout / ctx cancel / `try {}` around the loop | stopped at 200 ms / 100 ms / ok | stopped / stopped / ok | stopped / stopped / ok |
| Host access by default | none | **`std`/`os` globals and the process working dir mounted as WASI root**: user code read `go.mod` from disk; deleting the globals is bypassed by `import("qjs:std")`. Needs an empty root dir. | none (`std`/`os` not installed) |
| Correct line numbers in errors | yes | **no** (some runtime errors reported at line 1) | yes |
| Invocation overhead, fresh runtime (trivial code) | 0.13 ms | 5.6 ms | 0.28 ms |
| Invocation overhead, reused runtime | n/a | 0.79 ms | 0.15 ms |
| Transform 1,000 items (fresh) | 7.9 ms | 37.8 ms | 9.4 ms |
| Transform 10,000 items (fresh) | 80 ms | 374 ms | 92 ms |
| 100k items (~12 MB JSON) output, 64 MB limit | 0.38 s | 2.0 s | 0.41 s |
| Binary size added (stripped) | +8.2 MB | +3.6 MB | +2.3 MB |
| Other | — | `Close` panics after a deadline abort; `CloseOnContextDone` is process-global; WASM memory cap not configurable via its API | an OOM can surface as a bare `null` exception (mapped to memory-limit error) |

Reused runtimes (qjs and modernc) keep globals between runs: a second
invocation saw `globalThis.secret` set by the first.

## Decision

We will run the Code node on **modernc.org/quickjs**:

- **One fresh VM per invocation.** No reuse across invocations, because globals leak between runs. A fresh VM costs ~0.3 ms.
- **Limits per VM:** `SetMemoryLimit` (default 64 MB), `SetEvalTimeout` (default 5 s), `Interrupt()` on context cancellation, and a stack limit.
- **The JS harness from the spike:** user code is compiled with `new Function("items", "$vars", code)`. User errors come back as data with the line number and message. `console.*` output is captured with caps (1,000 lines, 4 KB each). Output must be an array of items.
- **No host functions in slice 1.** A capability-checked `fetch` may be added later as an explicit host function.
- **The `Sandbox` interface stays,** so the engine can be swapped.

goja and qjs are not used. Plugins ([ADR 0010](0010-node-tiers-wasm-plugins.md)) still target WASM on wazero, where cocon controls the module configuration (memory pages, filesystem) itself.

## Consequences

- Memory and time limits hold for every allocation pattern tested, with no host access by default and no cgo. The binary stays small (+2.3 MB).
- **Weaker isolation than WASM.** The engine is transpiled C running in-process. A memory-safety bug in QuickJS could corrupt the worker process, which a WASM boundary would contain. Mitigation if the threat model requires it (e.g. a public SaaS): run Code nodes in a separate sandbox worker role/process with OS limits (rlimits/cgroups). The `Sandbox` interface makes this a deployment change.
- Throughput is close to goja (~15% slower on 10k items). The input/output JSON round trip dominates. Passing data as structured values instead of JSON could be optimized later.
- Dependency on a single maintainer project (modernc.org), mitigated by the interface and by goja as a known fallback.

## Alternatives considered

- **QuickJS-WASM via fastschema/qjs** (ADR 0008's preference): rejected. Its memory limit is not enforced for large allocations, it exposes the host by default, error lines are wrong, it is ~4× slower, and the binding is immature. Writing our own wazero binding of QuickJS (with a configurable memory cap) remains an option if WASM isolation becomes mandatory.
- **goja**: rejected. It cannot enforce memory limits (one tenant could exhaust a worker) and is the largest binary.

## Notes

- 2026-12-11: spike module moved to `github.com/UemitCebi/cocon/spikes/…` (module path change, PR #6). No change to the decision or the measurements.
- 2026-12-12: module path changed to the vanity path `cocon.xebi.io` (spikes: `cocon.xebi.io/spikes/…`). No change to the decision.
- 2026-12-12: implemented in `internal/nodes/codenode`. Correction to the spike: `VM.SetMaxStackSize` counts JS call frames, not bytes. The spike's `1<<20` let deep recursion overflow the goroutine stack and kill the process; the node uses the library default (5,000 frames). No change to the decision.
