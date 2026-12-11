---
title: 0008 JavaScript Code node in a sandbox
status: deprecated
summary: The Code node runs JavaScript (no npm) in a sandbox with hard memory/CPU/time limits; WASM-based isolation preferred, final runtime chosen after the slice 0 spike.
---

# 0008. JavaScript Code node in a sandbox

- **Status:** superseded by [ADR 0015](0015-code-node-modernc-quickjs.md) — the spike rejected QuickJS-WASM (fastschema/qjs) and goja and chose modernc.org/quickjs
- **Date:** 2026-12-11

## Context

A Code node is needed from slice 1. In a multi-tenant installation, user code is untrusted and must not exhaust worker resources or reach the host. goja (in-process JavaScript) can interrupt execution but cannot enforce a memory limit.

## Decision

We will provide a JavaScript Code node without npm packages, behind a `Sandbox` interface with limits (default 64 MB memory, 5 s), no network or filesystem access in slice 1. Preferred runtime: QuickJS compiled to WebAssembly running in wazero, because it enforces memory limits and is the same isolation technology planned for plugins (ADR 0010). The choice between QuickJS-WASM and goja is finalized by the slice 0 spike; this ADR moves to *accepted* then. Python is not planned for now.

## Consequences

- Strong isolation and one sandbox technology for Code node and plugins.
- WASM adds per-invocation startup cost (to be measured) and limits JS to what QuickJS supports.

## Alternatives considered

- **goja only** — simplest, no memory limit.
- **Separate processes/containers per run** — strong isolation, high latency and operating cost.
