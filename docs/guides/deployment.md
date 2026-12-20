---
title: Deployment guide
status: current
summary: How the project is built and released to its environments.
related_code:
  - Dockerfile
  - deploy/postgres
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

1. Postgres 18+ and a database owned by an admin role with `CREATEROLE` (the admin user of RDS, Aurora, Cloud SQL, AlloyDB, Azure, Neon, Supabase, DigitalOcean, Aiven and similar services qualifies; a superuser works too). Create cocon's four roles once, as that admin, with real passwords:

   ```bash
   psql "$ADMIN_DATABASE_URL" -v ON_ERROR_STOP=1 \
     -v owner_password="$COCON_OWNER_PASSWORD" -v app_password="$COCON_APP_PASSWORD" \
     -f deploy/postgres/roles.psql
   ```

   No role needs `BYPASSRLS` ([ADR 0047](../decisions/0047-rls-role-policies.md)). Services that cannot create roles in SQL (Heroku Postgres, Fly Managed Postgres) are not supported. The Compose Postgres runs the same script on first start (`deploy/postgres/init/01-roles.sh`, passwords from `COCON_OWNER_PASSWORD` and `COCON_APP_PASSWORD`).
2. `cocon migrate up` with `COCON_MIGRATION_DATABASE_URL` pointing at `cocon_owner`.
3. `cocon serve --role=...` with `COCON_DATABASE_URL` pointing at `cocon_app`.
4. Once per tenant: `cocon admin bootstrap --tenant <slug> --email <owner email>` asks for the owner's password (or reads it with `--password-stdin`), creates a first project (`--project`, default `default`), and prints the URLs of the UI and the MCP endpoint and a personal API token. With Compose: `docker compose run --rm cocon admin bootstrap …`. Create further users through `/v1/users`.

`cocon serve` refuses to start when `COCON_DATABASE_URL` connects as a
superuser or a role with `BYPASSRLS`, since that would switch off tenant
isolation.

**Installations created before ADR 0047** keep working: migration 00028
adds the role policies, and `cocon serve` warns while `cocon_queue` or
`cocon_auth` still have `BYPASSRLS`. Remove it once, as a superuser:
`ALTER ROLE cocon_queue NOBYPASSRLS; ALTER ROLE cocon_auth NOBYPASSRLS;`.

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
