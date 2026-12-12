---
title: Architecture Overview
status: current
summary: High-level shape of the system — components and how they interact.
---

# Architecture overview

> Slice 1 in progress: the engine runs workflows end to end (workers, sweeper,
> core nodes); there is no API to start them yet. The target design lives in
> [the product spec](../SPEC.md) and [the engine design](../ENGINE.md); the
> module index below lists what is built.

## Components (planned)

- **API server** — REST/OpenAPI, auth, tenant context, RBAC ([spec §10, §12](../SPEC.md)).
- **Workers** — claim node runs from Postgres, execute nodes, commit results ([engine §5](../ENGINE.md)).
- **Sweeper/scheduler** — lease recovery, deadlines, later durable timers.
- **Postgres** — single source of truth: definitions, versions, executions, queue, RLS.
- **Sandbox** — WASM-based isolation for the Code node and future plugins.

One Go binary runs these roles (`cocon serve --role=api|worker|scheduler|all`).

## How a request/task flows

Manual run: `POST /v1/workflows/{id}/executions` → execution + trigger node run
inserted → worker claims → node executes → commit transaction stores outputs and
lets the pure planner enqueue the next ready nodes → repeat until terminal.

## Module index

- [cli](modules/cli.md) — binary, commands, roles, configuration, logging.
- [api](modules/api.md) — HTTP API and OpenAPI contract.
- [auth](modules/auth.md) — passwords, API tokens, roles and permissions.
- [store](modules/store.md) — Postgres access, RLS tenant scoping, migrations.
- [workflow](modules/workflow.md) — definition format, parsing, version IDs, structural validation.
- [engine/graph](modules/engine-graph.md) — compiled graph: order, fan-in, loops and scopes.
- [engine/planner](modules/engine-planner.md) — pure scheduling: enqueue, skip, finish.
- [expression](modules/expression.md) — `{{ }}` parameter expressions.
- [crypto](modules/crypto.md) — envelope encryption primitives.
- [credential](modules/credential.md) — encrypted credential vault.
- [netguard](modules/netguard.md) — guarded outbound HTTP client.
- [nodes/httpnode](modules/nodes-httpnode.md) — HTTP Request node and HTTP credential types.
- [nodes/pgnode](modules/nodes-pgnode.md) — Postgres node and `postgres` credential type.
- [nodes/codenode](modules/nodes-codenode.md) — Code node: JavaScript in a QuickJS sandbox.
- [engine/registry](modules/engine-registry.md) — installed node types.
- [engine/runner](modules/engine-runner.md) — start/cancel, workers, crash sweeper.
- [nodes/core](modules/nodes-core.md) — built-in core nodes.
- [sdk](modules/sdk.md) — public node SDK (`pkg/sdk`).
