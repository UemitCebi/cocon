---
title: Deployment guide
status: current
summary: How the project is built and released to its environments.
---

# Deployment guide

There is no hosted environment yet. The deployable artifact is the container
image built from the root `Dockerfile` (static binary on distroless, non-root).

## Build

```bash
docker build --build-arg VERSION=$(git describe --tags --always) \
  --build-arg COMMIT=$(git rev-parse --short HEAD) -t cocon .
```

## Run order

1. Postgres 18+ with the roles `cocon_owner`, `cocon_app` and `cocon_queue` and `public` owned by `cocon_owner` (`deploy/postgres/init/01-roles.sql`, run once as a superuser; set real passwords).
2. `cocon migrate up` with `COCON_MIGRATION_DATABASE_URL` pointing at `cocon_owner`.
3. `cocon serve --role=...` with `COCON_DATABASE_URL` pointing at `cocon_app`.

`compose.yaml` wires exactly this order for local use. Probes: `/healthz`
(liveness), `/readyz` (readiness). Kubernetes/Helm comes later.
