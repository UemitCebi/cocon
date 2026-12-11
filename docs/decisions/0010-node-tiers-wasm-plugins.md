---
title: 0010 Three-tier node system with WASM plugins
status: current
summary: Nodes come as built-in Go code, declarative definitions (YAML/OpenAPI) or sandboxed WASM plugins, all implementing one SDK contract.
---

# 0010. Three-tier node system with WASM plugins

- **Status:** accepted
- **Date:** 2026-12-11

## Context

Integration breadth decides adoption, and third-party nodes should be plug-and-play. In a multi-tenant system, third-party code is untrusted.

## Decision

We will support three tiers behind one SDK contract (`Describe`/`Execute`): built-in Go nodes (slice 1), declarative nodes defined in YAML/JSON or generated from OpenAPI specs and executed by the trusted HTTP engine (slice 2), and WASM plugins running in wazero with capability-based host functions (later).

## Consequences

- Most integrations ("call a REST API with auth") need no code and are safe.
- Plugins can be written in any language that compiles to WASM.
- The WASM ABI must mirror the SDK, so SDK changes cost more.

## Alternatives considered

- **gRPC process plugins (hashicorp/go-plugin)** — any language, but weaker isolation and process management overhead.
- **Compile-in only** — no third-party ecosystem.
