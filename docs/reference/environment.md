---
title: Environment variables
status: current
summary: Environment variables the project reads, and what they do.
---

# Environment variables

All configuration is read from the environment (`internal/config`). For local
host runs, copy `.env.example` to `.env`; Taskfile loads it.

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `COCON_DATABASE_URL` | yes | — | Postgres URL for the application. Must use the `cocon_app` role (subject to RLS), never the owner or a superuser. |
| `COCON_MIGRATION_DATABASE_URL` | no | `COCON_DATABASE_URL` | Postgres URL used by `cocon migrate`; must be the schema owner `cocon_owner` (not a superuser). |
| `COCON_HTTP_ADDR` | no | `:8080` | Listen address of the API role. |
| `COCON_METRICS_ADDR` | no | `127.0.0.1:9464` | Listen address of `GET /metrics` (Prometheus, [ADR 0020](../decisions/0020-observability.md)); `off` disables it. Unauthenticated and names tenant IDs: do not expose publicly. Each process on a host needs its own address; in containers use `0.0.0.0:9464`. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | no | — | Enables tracing: OTLP over HTTP/protobuf to this collector (e.g. `http://otel-collector:4318`). `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, `OTEL_EXPORTER_OTLP_HEADERS`, `OTEL_TRACES_SAMPLER(_ARG)`, `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` and `OTEL_SDK_DISABLED` work as specified by OpenTelemetry ([tracing](../architecture/modules/tracing.md)). |
| `COCON_LOG_LEVEL` | no | `info` | `debug`, `info`, `warn`, `error`. |
| `COCON_LOG_FORMAT` | no | `json` | `json` or `text`. |
| `COCON_SHUTDOWN_TIMEOUT` | no | `30s` | Grace period for in-flight requests on shutdown (Go duration). |
| `COCON_WORKER_ID` | no | `<hostname>-<pid>` | Identifies the worker in leases and logs; must be unique per process. |
| `COCON_WORKER_CONCURRENCY` | no | `16` | Node runs a worker executes in parallel (1–1024). |
| `COCON_WORKER_LEASE` | no | `30s` | Lease of a claimed node run (300ms–1h). Heartbeats renew it every lease/3, which is also how fast a cancel reaches a running node; a crashed worker's runs are recovered once it expires. |
| `COCON_SWEEP_INTERVAL` | no | `10s` | How often the scheduler role recovers runs with expired leases (100ms–1h). |
| `COCON_DATABASE_MAX_CONNS` | no | worker concurrency + 8 | Size of the Postgres connection pool (2–10000). The worker's and the API's `LISTEN` use one extra dedicated connection each. |
| `COCON_MASTER_KEY` | no | — | Base64 32-byte key that wraps tenant keys for credentials ([ADR 0018](../decisions/0018-credentials-and-outbound-http.md)). Without it nodes cannot use credentials. Generate with `openssl rand -base64 32`; losing it loses all credentials. The Compose value is a public development key. |
| `COCON_MASTER_KEY_FILE` | no | — | Path of a file containing the master key (alternative to `COCON_MASTER_KEY`, e.g. a Docker/Kubernetes secret). |
| `COCON_MASTER_KEY_PREVIOUS` | no | — | The master key being rotated away from ([ADR 0048](../decisions/0048-master-key-rotation.md)): tenant keys it wraps stay readable until `cocon admin rotate-master-key` has re-wrapped them. Requires `COCON_MASTER_KEY` (the new key) and must differ from it. Remove it after the rotation. |
| `COCON_MASTER_KEY_PREVIOUS_FILE` | no | — | Path of a file containing the previous master key; an empty file means none (the Compose bundle always mounts one). |
| `COCON_HTTP_ALLOWED_CIDRS` | no | — | Comma-separated CIDRs/IPs that nodes may reach although they are internal ranges (e.g. `10.20.0.0/16`). Applies to HTTP and Postgres nodes. |
| `COCON_PUBLIC_URL` | no | `http://localhost:8080` | Externally reachable base URL of the API; sets the OAuth2 redirect origin ([guide](../guides/oauth2.md)) and is used in webhook URLs shown by the API and in resume URLs (`execution.resumeUrl`). |
| `COCON_BLOB_DIR` | no | — | Directory for binary data (files in items, [ADR 0024](../decisions/0024-workflow-plumbing.md)); shared by all cocon processes. Unset (and no `COCON_BLOB_S3_BUCKET`): binary data is disabled (webhook binary bodies stay inline as `bodyBase64`). |
| `COCON_BLOB_S3_BUCKET` | no | — | Store binary data in this S3 bucket instead of `COCON_BLOB_DIR` ([ADR 0038](../decisions/0038-s3-blob-backend.md)); not both. Checked at startup. Temporary files go to `TMPDIR`. |
| `COCON_BLOB_S3_PREFIX` | no | — | Key prefix inside the bucket (e.g. `cocon/`); objects are `{prefix}{tenant}/{aa}/{sha256}`. |
| `COCON_BLOB_S3_ENDPOINT` | no | AWS | URL of an S3-compatible service (MinIO, R2, Hetzner, …), addressed path-style. |
| `COCON_BLOB_S3_REGION` | no | `us-east-1` | Region used for signing. |
| `COCON_BLOB_S3_ACCESS_KEY_ID` | with bucket | — | Access key of the bucket's account. |
| `COCON_BLOB_S3_SECRET_ACCESS_KEY` | with bucket | — | Secret key; or `COCON_BLOB_S3_SECRET_ACCESS_KEY_FILE` with the path of a file containing it (not both). |
| `COCON_BLOB_MAX_SIZE` | no | `268435456` | Largest blob in bytes (1024 to 16 GiB). |
| `COCON_OFFLOAD_THRESHOLD` | no | `1048576` | Node outputs larger than this (bytes) are stored in the blob store instead of the database; `0` never offloads. Needs a blob store (`COCON_BLOB_DIR` or `COCON_BLOB_S3_BUCKET`). |
| `COCON_WEBHOOK_MAX_BODY` | no | `1048576` | Largest webhook request body in bytes (1024 to 256 MiB); larger requests get 413. |
| `COCON_WEBHOOK_RATE_LIMIT` | no | `600` | Default requests per minute per webhook and API process (a trigger's `rateLimitPerMinute` overrides it); excess gets 429. |
| `COCON_WEBHOOK_RESPONSE_TIMEOUT` | no | `30s` | How long a webhook in response mode `lastNode` or `responseNode` waits for the answer before it gets 202 with the execution id (100ms–1h). |

## CLI client

Read by the remote commands (`validate` needs none of them; `test`,
`plan`, `deploy`, `pull`, `agent-token`).

| Variable | Default | Description |
|---|---|---|
| `COCON_URL` | the `cocon login` server | Server URL; `--url` wins over it. |
| `COCON_TOKEN` | the `cocon login` token | Personal API token (`cct_…`); wins over the stored login. The stored token is never sent to a server other than its own ([ADR 0051](../decisions/0051-cli-login.md)). |
| `COCON_CONFIG_DIR` | `cocon` in the OS user config directory | Where `cocon login` keeps `config.json` (mode 0600). |
| `COCON_AGENT_TOKEN` | — | Not read by cocon: the MCP configurations printed by `cocon agent-token create` read the agent token from it. |
