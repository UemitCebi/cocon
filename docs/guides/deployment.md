---
title: Deployment guide
status: current
summary: How the project is built and released to its environments.
related_code:
  - Dockerfile
  - deploy/compose
  - deploy/postgres
  - deploy/helm
  - deploy/systemd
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
  away from the server. Rotate the key with `./rotate-master-key.sh`
  ([below](#rotating-the-master-key)).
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
  master key must be the one the backup was taken with (after a rotation:
  `secrets/master_key.<time>.old`).

## Single VM (systemd)

[`deploy/systemd`](../../deploy/systemd/README.md) runs one `cocon serve
--role=all` process as the system user `cocon`, without containers:
`cocon-migrate.service` applies migrations as `cocon_owner` before every
(re)start of `cocon.service`, settings live in `/etc/cocon/cocon.env`, the
master key in `/etc/cocon/master_key` (`root:cocon 640`), binary data in
`/var/lib/cocon/blobs`. The unit uses systemd's sandboxing
(`systemd-analyze security`: 1.2, "OK"), which the JavaScript code node runs
under unchanged. Put a TLS proxy in front of `127.0.0.1:8080`. The README
has the install, upgrade, backup and master key rotation commands;
`test/systemd/systemd-test.sh` (CI job `systemd`) runs them on Debian 12.

## Kubernetes (Helm)

[`deploy/helm/cocon`](../../deploy/helm/cocon/README.md) runs `api`,
`worker` and `scheduler` Deployments against an **external Postgres**
([ADR 0049](../decisions/0049-helm-chart.md)): a managed service (RDS,
Cloud SQL, Azure, …) or an operator such as CloudNativePG. Postgres needs
cocon's roles once, created by an admin with `CREATEROLE`
([ADR 0047](../decisions/0047-rls-role-policies.md)):

```bash
psql "$ADMIN_DATABASE_URL" -v ON_ERROR_STOP=1 \
  -v owner_password="$COCON_OWNER_PASSWORD" -v app_password="$COCON_APP_PASSWORD" \
  -f deploy/postgres/roles.psql

kubectl create namespace cocon
kubectl -n cocon create secret generic cocon-secrets \
  --from-literal=database-url="postgres://cocon_app:$COCON_APP_PASSWORD@db.example.com:5432/cocon?sslmode=require" \
  --from-literal=migration-database-url="postgres://cocon_owner:$COCON_OWNER_PASSWORD@db.example.com:5432/cocon?sslmode=require" \
  --from-literal=master-key="$(openssl rand -base64 32)"

helm install cocon deploy/helm/cocon -n cocon \
  --set publicURL=https://cocon.example.com \
  --set secrets.existingSecret=cocon-secrets \
  --set ingress.enabled=true --set ingress.host=cocon.example.com

kubectl -n cocon exec -it deploy/cocon-api -- \
  cocon admin bootstrap --tenant acme --email you@example.com
```

- **Migrations** run in a `pre-install`/`pre-upgrade` hook Job with
  `migration-database-url`; the long-running pods only get the `cocon_app`
  URL. `helm upgrade` migrates before any pod with the new image starts.
- **Binary data:** pods share no disk, so set `blobs.s3.*` (S3 or an
  S3-compatible service; the secret key goes into the Secret as
  `s3-secret-access-key`) or `blobs.existingClaim` (a ReadWriteMany
  volume). Without either, binary data is disabled.
- **Scaling:** `worker.replicas`, or `worker.autoscaling.enabled` (CPU).
  Node runs are I/O-bound, so queue depth is the better signal: scale with
  KEDA on `sum(cocon_queue_node_runs{state="ready"})`. Any number of
  schedulers may run (`scheduler.replicas: 2` for availability).
- **Hardening:** pods run as uid 65532, read-only, without capabilities or
  a service account token; `networkPolicy.enabled` limits ingress to the
  API port and metrics to the monitoring namespace;
  `metrics.serviceMonitor.enabled` for the Prometheus Operator. Pin
  `image.digest` and verify it with cosign ([Image](#image)).
- **Master key rotation:** with `existingSecret`, add the new key as
  `master-key` and the old one as `master-key-previous`, `kubectl rollout
  restart deploy -l app.kubernetes.io/instance=cocon`, run `kubectl exec
  deploy/cocon-api -- cocon admin rotate-master-key`, remove
  `master-key-previous` and restart again. With chart-managed secrets, set
  `secrets.masterKey`/`secrets.masterKeyPrevious` and `helm upgrade`
  (pods restart on a changed Secret).
- `values.yaml` documents every setting; `test/helm/helm-test.sh` (CI job
  `helm`) installs, upgrades and rotates on kind.

## Rotating the master key

The master key wraps one key per tenant ([ADR 0018](../decisions/0018-credentials-and-outbound-http.md));
rotating it re-wraps those keys, and credentials keep working throughout
([ADR 0048](../decisions/0048-master-key-rotation.md)). With the Compose
bundle:

```bash
cd deploy/compose
./rotate-master-key.sh
```

The script writes a new `secrets/master_key` (the old key goes to
`secrets/master_key_previous` and `secrets/master_key.<time>.old`), restarts
`api`, `worker` and `scheduler` so they read both keys, runs `cocon admin
rotate-master-key`, empties `secrets/master_key_previous` and restarts them
again. Then back up the new key. **Keep the `.old` key as long as you keep
backups taken before the rotation**: restoring one needs the key it was
taken with.

Elsewhere follow the same three steps (Helm: [above](#kubernetes-helm);
systemd: [`deploy/systemd/README.md`](../../deploy/systemd/README.md)):

1. Generate a key (`openssl rand -base64 32`). Set it as `COCON_MASTER_KEY`
   and the old key as `COCON_MASTER_KEY_PREVIOUS` (or the `_FILE`
   variants) on every cocon process, and restart them.
2. Run `cocon admin rotate-master-key` with the same configuration. It
   prints how many tenant keys it re-wrapped. It is safe to run again; it
   fails, without losing anything, if a tenant key is wrapped by neither key.
3. Remove `COCON_MASTER_KEY_PREVIOUS` and restart. Running the command now
   (without a previous key) checks that every tenant key is on the new one.

Bundles created before this script existed lack the empty secret file the
Compose file now expects: create it with `touch secrets/master_key_previous
&& chmod 644 secrets/master_key_previous`.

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
