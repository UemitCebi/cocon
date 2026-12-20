---
title: Deployment guide
status: current
summary: How the project is built and released to its environments.
related_code:
  - Dockerfile
  - deploy/compose
  - deploy/postgres
  - .github/workflows/image.yml
---

# Deployment guide

There is no hosted environment yet. The deployable artifact is the container
image built from the root `Dockerfile`: a static binary on distroless,
non-root (uid 65532), for `linux/amd64` and `linux/arm64`
([ADR 0046](../decisions/0046-release-artifacts.md)).

## Single server (Docker Compose)

[`deploy/compose/`](../../deploy/compose/README.md) is the production setup
for one server: Caddy with automatic TLS, Postgres 18 with a persistent
volume, separate `api`, `worker` (2 replicas) and `scheduler` containers,
and a `backup` service.

```bash
cd deploy/compose
./init.sh cocon.example.com      # .env with generated passwords, secrets/master_key
docker compose up -d --wait
docker compose run --rm api admin bootstrap --tenant acme --email you@example.com
```

- **Networks:** only Caddy publishes ports (80, 443). Postgres and the
  cocon processes share an internal network without internet access;
  workers also join an egress network to reach the systems workflows call
  (still behind the network guard). Metrics (`:9464`) stay on the internal
  network.
- **Containers:** cocon runs read-only, as uid 65532, without capabilities
  and with `no-new-privileges`. Health checks use `cocon healthcheck`
  (`/readyz` for the API, `/healthz` on the metrics listener for workers and
  the scheduler).
- **Secrets:** database passwords live in `.env` (mode 600); the credential
  master key is the file `secrets/master_key`, mounted as a Compose secret
  (`COCON_MASTER_KEY_FILE`). `init.sh` never overwrites either. Back both up
  away from the server.
- **Scaling workers:** `docker compose up -d --scale worker=4` (or
  `COCON_WORKERS` in `.env`).
- **Upgrades:** set `COCON_VERSION` in `.env` (pin a version in
  production), then `docker compose pull && docker compose up -d`; the
  `migrate` service applies new migrations before the cocon processes start.
- **Backups:** the `backup` service writes `backups/cocon-<time>.dump`
  (`pg_dump` custom format) and `backups/cocon-<time>-blobs.tar.gz` every
  `COCON_BACKUP_INTERVAL_HOURS` (24) and keeps them `COCON_BACKUP_KEEP_DAYS`
  (14). Take one now with `docker compose exec backup sh /cocon/backup.sh
  once`. Copy `backups/` off the server.
- **Restore:** `./restore.sh backups/cocon-<time>.dump` stops cocon,
  replaces the database and binary data, runs migrations and starts
  everything again. On a new server, first restore `.env` and `secrets/`,
  then `docker compose up -d --wait postgres`, then `./restore.sh`; the
  roles come from the init script and must have the same passwords, and the
  master key must be the old one.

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
