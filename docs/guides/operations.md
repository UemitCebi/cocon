---
title: Operations guide
status: current
summary: Running cocon in production — choosing an install, hardening checklist, TLS, keys, backup and restore, upgrades, scaling, monitoring (dashboard, alerts with runbooks), troubleshooting.
related_code:
  - deploy/monitoring
  - deploy/compose
  - deploy/helm
  - deploy/systemd
  - test/monitoring
  - SECURITY.md
---

# Operations guide

How to run cocon once it is installed. Installing is in the
[deployment guide](deployment.md); every variable is in the
[environment reference](../reference/environment.md). cocon is pre-1.0:
pin versions and read the release notes before upgrading.

## Choose an install

| | Compose ([`deploy/compose`](../../deploy/compose/README.md)) | Helm ([`deploy/helm/cocon`](../../deploy/helm/cocon/README.md)) | systemd ([`deploy/systemd`](../../deploy/systemd/README.md)) |
|---|---|---|---|
| For | one server, everything included | an existing Kubernetes cluster | one VM without containers |
| Postgres | bundled (container, volume) | external: managed or CloudNativePG | external or local package |
| TLS | Caddy, automatic certificates | your Ingress (cert-manager) | your proxy |
| Backups | built in (`backup` service, `restore.sh`) | the database service's (snapshots, PITR) | yours (`pg_dump`) |
| Scaling | `--scale worker=N` | replicas, HPA or KEDA | one process (`--role=all`) |
| Tested in CI by | `test/install/install-test.sh` | `test/helm/helm-test.sh` | `test/systemd/systemd-test.sh` |

All three run the same signed image or binary, migrate before the new
version starts, and keep the owner's database password away from the
long-running processes.

## Before production: checklist

Review the [threat model](../architecture/threat-model.md) with the people
who own deployment, workflow publication and agent permissions.

- [ ] **Image pinned and verified:** a version or digest, never `edge`;
  `cosign verify` as in the [deployment guide](deployment.md#image).
- [ ] **Database roles from `roles.psql`:** cocon connects as `cocon_app`
  (subject to row-level security); `cocon serve` refuses a superuser or a
  `BYPASSRLS` role. `cocon_owner` is only in the migration step.
- [ ] **TLS in front of the API,** `COCON_PUBLIC_URL` set to the `https://`
  address (it builds links, webhook URLs and the MCP endpoint).
- [ ] **Master key generated** (`openssl rand -base64 32`), stored as a file
  or secret, **backed up away from the database backups.** Without it
  stored credentials are lost; with it and a database dump they are
  readable.
- [ ] **Metrics not public:** `COCON_METRICS_ADDR` stays on an internal
  network or `127.0.0.1` (unauthenticated, names tenant IDs).
- [ ] **Outbound network:** nodes cannot reach private, loopback,
  link-local (cloud metadata) or other internal ranges. Allow only what
  workflows must reach with `COCON_HTTP_ALLOWED_CIDRS`, as narrow as
  possible. Allow worker egress to required services. For
  [delegated OAuth](oauth2.md), both the API and worker need access to
  the provider's token endpoint.
- [ ] **Backups scheduled and one restore tested** (below).
- [ ] **Alerts loaded** (below) and routed to someone.
- [ ] **Owner password set** (bootstrap) and personal tokens short-lived;
  agents get agent tokens with only the capabilities they need
  ([agents guide](agents-mcp.md)).
- [ ] **Vulnerability reports** go to the maintainers as described in
  [`SECURITY.md`](../../SECURITY.md); watch the repository's releases.

Containers in all three bundles run as uid 65532 with a read-only root
file system, no capabilities and `no-new-privileges`; the systemd unit uses
the equivalent sandboxing (`systemd-analyze security`: 1.2).

## TLS and proxies

The API speaks plain HTTP on `:8080`; terminate TLS in front of it. The
Compose bundle uses Caddy (automatic certificates, HSTS); with Helm use an
Ingress with cert-manager; on a VM, Caddy with
`reverse_proxy 127.0.0.1:8080` is enough. The proxy must pass the whole
path space: the UI is under `/ui/`, agents use `/mcp`, webhooks
`/v1/hooks/…`. Webhook callers and agents need to reach it; the metrics
port never.

## Keys and secrets

| Secret | Where | Rotate |
|---|---|---|
| Master key | `COCON_MASTER_KEY_FILE` (file, Compose/Kubernetes secret) | [`rotate-master-key`](deployment.md#rotating-the-master-key), no downtime ([ADR 0048](../decisions/0048-master-key-rotation.md)) |
| `cocon_app` password | `COCON_DATABASE_URL` | `ALTER ROLE cocon_app PASSWORD …`, update the URL, restart |
| `cocon_owner` password | `COCON_MIGRATION_DATABASE_URL` (migration step only) | same, then the next migration uses it |
| API and agent tokens | issued per user/agent | revoke and reissue through the API or UI |
| Workflow credentials | encrypted in the database | update them in cocon; rotating the master key does not change them |

After a master key rotation, keep the old key as long as backups taken
before it: restoring such a backup needs it.

## Backup and restore

What to back up, and where it must not end up together:

1. **The database** (all workflows, executions, encrypted credentials).
2. **Binary data:** the blob directory or the S3 bucket (enable versioning
   on the bucket).
3. **The master key and the configuration** (`.env`, `secrets/`,
   `/etc/cocon`, Kubernetes Secrets): separately from 1 and 2.

| Install | Backup | Restore |
|---|---|---|
| Compose | `backup` service: `pg_dump` + blobs every `COCON_BACKUP_INTERVAL_HOURS`, kept `COCON_BACKUP_KEEP_DAYS`; copy `backups/` off the server | `./restore.sh backups/cocon-<time>.dump` (tested in CI on every change) |
| Helm | your Postgres service's snapshots or point-in-time recovery; bucket versioning | restore the database, then `helm upgrade` (migrations run) |
| systemd | `pg_dump -Fc` and `/var/lib/cocon/blobs` on a timer | `pg_restore` into an empty database with the roles from `roles.psql`, copy blobs back, `systemctl restart cocon` |

Test a restore after installing and after every major upgrade. Runs that
were in flight when the backup was taken resume or are marked interrupted
on start, like after a crash.

## Upgrades and migrations

1. Read the release notes (pre-1.0: breaking changes are possible and are
   called out).
2. Take a backup.
3. Change the version: `COCON_VERSION` in `.env` + `docker compose pull &&
   docker compose up -d`; `helm upgrade` with the new chart (its
   `appVersion` is the matching release) or `--set image.tag=…`; or
   `install.sh` with `COCON_VERSION=vX.Y.Z` + `systemctl restart cocon`.
   The bundles in each release default to that release
   (`scripts/set-version.sh`, checked by the release workflow).
4. Check: `curl https://<host>/readyz`, or `helm test <release>` on
   Kubernetes.

Migrations run first (Compose `migrate` service, Helm hook Job,
`cocon-migrate.service`) and only then do processes with the new version
start; a process refuses to start against a schema older than it needs
("run `cocon migrate up`"). Pre-1.0, processes of the previous version are
not guaranteed to work against the new schema while a rolling update
finishes; when the release notes say so, stop all cocon processes before
upgrading. Downgrades are not supported: go back by restoring the backup
from step 2.

## Scaling

- **Workers** do the work: `COCON_WORKER_CONCURRENCY` node runs per process
  (16), any number of processes. Node runs mostly wait on I/O, so raise
  concurrency before adding processes, and scale on queue depth rather
  than CPU (KEDA on `sum(cocon_queue_node_runs{state="ready"})`).
- **API** processes are stateless: add replicas behind the proxy.
- **Schedulers:** any number may run; schedules still fire once. Two give
  availability.
- **Database connections:** each process opens a pool of
  `COCON_DATABASE_MAX_CONNS` (default: worker concurrency + 8) plus one for
  `LISTEN`. Keep the sum across processes below the server's
  `max_connections`, or put PgBouncer (transaction mode is not supported:
  cocon uses `LISTEN` and session settings) in front.
- **Noisy tenants** are bounded by a per-tenant cap on running node runs
  (`tenants.max_running_node_runs`); one tenant's backlog shows as its own
  `cocon_queue_oldest_ready_age_seconds`.

## Monitoring

Every process serves Prometheus metrics at `GET /metrics` on
`COCON_METRICS_ADDR` (9464 in containers; the
[metrics module](../architecture/modules/metrics.md) lists them). Shipped
with the repository and checked in CI (`test/monitoring/check.sh`:
promtool rule tests, every dashboard query parsed, the dashboard loaded
into Grafana):

- **Dashboard** [`deploy/monitoring/grafana/cocon.json`](../../deploy/monitoring/grafana/cocon.json):
  overview stats, queue (state, oldest ready per tenant, claims), node runs
  (outcomes, failures by type, p95 time, lease expiries), API (status, p95
  by route), processes (memory, CPU, goroutines, versions). Import it in
  Grafana (Dashboards → New → Import) and pick the Prometheus data source.
- **Alerts** [`deploy/monitoring/cocon-rules.yaml`](../../deploy/monitoring/cocon-rules.yaml):
  load as a Prometheus rule file, or with the Prometheus Operator set the
  chart's `metrics.prometheusRule.enabled` (and
  `metrics.serviceMonitor.enabled` for scraping). The scrape job's name
  must contain `cocon`.

| Alert | Severity | Meaning | First response |
|---|---|---|---|
| `CoconAbsent` | critical | no cocon process scraped for 5 min | is anything running? `docker compose ps`, `kubectl get pods`, `systemctl status cocon`; then the scrape config |
| `CoconTargetDown` | warning | one process's metrics endpoint is down | that process's logs; OOM kills (`kubectl describe pod`, `journalctl -k`) |
| `CoconClaimErrors` | critical | workers cannot claim work: nothing progresses | database reachable? connection limit reached? worker logs |
| `CoconQueueBacklog` | warning | a tenant's oldest ready run waits > 5 min | if all tenants: add workers or concurrency; if one: its concurrency cap or a flood from one workflow |
| `CoconQueueStatsFailing` | warning | queue statistics query fails | database health; the gauges are missing meanwhile |
| `CoconLeaseExpiries` | warning | runs lost their worker mid-run | worker restarts, OOM kills, evictions; lower concurrency or raise memory |
| `CoconNodeFailures` | warning | > 20% of one node type's runs fail | the failing executions in the UI: a changed API, expired credentials, a blocked destination |
| `CoconAPIErrors` | critical | > 5% of API requests return 5xx | API logs (each line has a `trace_id`), database health |
| `CoconAPISlow` | warning | p95 of reads > 1 s for 15 min | database load: slow queries, missing `ANALYZE`, connection pool waits |

**Logs** are JSON on stderr (`COCON_LOG_FORMAT=text` for humans), with
`trace_id` on access and worker lines. **Traces:** set
`OTEL_EXPORTER_OTLP_ENDPOINT` to an OTLP/HTTP collector (port 4318); one
execution is one trace (API request → `execution.start` → a span per node
attempt) even across workers.

## Troubleshooting

Symptoms, causes and fixes for operators are in the
[troubleshooting guide](troubleshooting.md).
