---
title: Architecture Overview
status: current
summary: High-level shape of the system — components and how they interact.
---

# Architecture overview

> Spec phase: the system is not built yet. The authoritative design lives in
> [the product spec](../SPEC.md) and [the engine design](../ENGINE.md); this page
> will become the overview of what actually exists once code lands.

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

<!-- Link to docs/architecture/modules/*.md as you add them. -->
