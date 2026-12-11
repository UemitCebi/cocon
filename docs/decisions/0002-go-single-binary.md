---
title: 0002 Go single binary with runtime roles
status: current
summary: cocon is written in Go and shipped as one binary whose role (api, worker, scheduler, all) is chosen at start.
---

# 0002. Go single binary with runtime roles

- **Status:** accepted
- **Date:** 2026-12-11

## Context

cocon must be cheap to self-host, run locally with Docker Compose and later scale on Kubernetes. Workflow execution is highly concurrent and IO-bound.

## Decision

We will implement cocon in Go and ship a single static binary. The role is selected at start: `cocon serve --role=api|worker|scheduler|all`. Local development and small installs run `all`; scaling means running more `worker` replicas.

## Consequences

- Goroutines and `context.Context` give cheap concurrency, cancellation and timeouts per node.
- One artifact to build, version and deploy; no inter-service versioning in early slices.
- Roles share code paths, so module boundaries must be kept clean by discipline (internal packages) rather than by process boundaries.
- Go is not the language of most potential node authors; this is addressed by declarative and WASM nodes (ADR 0010).

## Alternatives considered

- **TypeScript/Node.js (like n8n)** — larger integration ecosystem, but weaker concurrency/resource story and the dissatisfaction that motivated the project.
- **Microservices from the start** — premature for a solo pilot.
