---
title: Deployment guide
status: current
summary: How the project is built and released to its environments.
related_code:
  - Dockerfile
  - .github/workflows/image.yml
---

# Deployment guide

There is no hosted environment yet. The deployable artifact is the container
image built from the root `Dockerfile`: a static binary on distroless,
non-root (uid 65532), for `linux/amd64` and `linux/arm64`
([ADR 0046](../decisions/0046-release-artifacts.md)).

## Image

CI (`.github/workflows/image.yml`) builds both platforms on every pull
request and push to `main` and smoke-tests each (`cocon version`, non-root
user), with an SBOM and provenance attestation. It pushes to
`ghcr.io/uemitcebi/cocon` and signs with cosign (keyless) only for a tag
`v*` or a manual run with `push` enabled. Verify a pulled image:

```bash
cosign verify ghcr.io/uemitcebi/cocon:<tag> \
  --certificate-identity-regexp '^https://github.com/UemitCebi/cocon/\.github/workflows/image\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Build locally

```bash
docker build --build-arg VERSION=$(git describe --tags --always) \
  --build-arg COMMIT=$(git rev-parse --short HEAD) -t cocon .
# both platforms (cross-compiled, no emulation needed for the build):
docker buildx build --platform linux/amd64,linux/arm64 -t cocon .
```

## Run order

1. Postgres 18+ with the roles `cocon_owner`, `cocon_app`, `cocon_queue` and `cocon_auth` and `public` owned by `cocon_owner` (`deploy/postgres/init/01-roles.sql`, run once as a superuser; set real passwords). Databases initialized before `cocon_auth` existed need it once before migration 00005, as a superuser:
   `CREATE ROLE cocon_auth NOLOGIN NOSUPERUSER BYPASSRLS NOCREATEDB NOCREATEROLE; GRANT cocon_auth TO cocon_owner;` (the migration fails with this hint otherwise).
2. `cocon migrate up` with `COCON_MIGRATION_DATABASE_URL` pointing at `cocon_owner`.
3. `cocon serve --role=...` with `COCON_DATABASE_URL` pointing at `cocon_app`.
4. Once per tenant: `cocon admin bootstrap --tenant <slug> --email <owner email>` prints a personal API token; set the owner's password with `PUT /v1/me/password` and create further users through `/v1/users`.

`compose.yaml` wires exactly this order for local use. Probes: `/healthz`
(liveness), `/readyz` (readiness). Kubernetes/Helm comes later.

## Monitoring

Every `cocon serve` process serves Prometheus metrics at `GET /metrics` on
`COCON_METRICS_ADDR` (default `127.0.0.1:9464`; Compose publishes it on
`127.0.0.1:9464`). The endpoint is unauthenticated and its queue gauges name
tenant IDs: keep it on an internal network. Useful signals
([metrics module](../architecture/modules/metrics.md)):

- `cocon_queue_oldest_ready_age_seconds` rising: workers cannot keep up (or a tenant hits its cap).
- `cocon_lease_expiries_total`: workers crashed or were killed mid-run.
- `rate(cocon_node_run_duration_seconds_count{outcome="failed"}[5m])` by `node_type`: failing integrations.
- `cocon_queue_stats_up == 0`: the queue statistics query fails.

Traces: set `OTEL_EXPORTER_OTLP_ENDPOINT` to an OTLP/HTTP collector (port
4318). One execution is one trace (API request → `execution.start` → a span
per node attempt), even when its nodes run on different workers; access and
worker logs carry the `trace_id`.
