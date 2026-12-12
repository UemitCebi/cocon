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

1. Postgres 18+ with the roles `cocon_owner`, `cocon_app`, `cocon_queue` and `cocon_auth` and `public` owned by `cocon_owner` (`deploy/postgres/init/01-roles.sql`, run once as a superuser; set real passwords). Databases initialized before `cocon_auth` existed need it once before migration 00005, as a superuser:
   `CREATE ROLE cocon_auth NOLOGIN NOSUPERUSER BYPASSRLS NOCREATEDB NOCREATEROLE; GRANT cocon_auth TO cocon_owner;` (the migration fails with this hint otherwise).
2. `cocon migrate up` with `COCON_MIGRATION_DATABASE_URL` pointing at `cocon_owner`.
3. `cocon serve --role=...` with `COCON_DATABASE_URL` pointing at `cocon_app`.
4. Once per tenant: `cocon admin bootstrap --tenant <slug> --email <owner email>` prints a personal API token; set the owner's password with `PUT /v1/me/password` and create further users through `/v1/users`.

`compose.yaml` wires exactly this order for local use. Probes: `/healthz`
(liveness), `/readyz` (readiness). Kubernetes/Helm comes later.
