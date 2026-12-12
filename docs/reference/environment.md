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
| `COCON_LOG_LEVEL` | no | `info` | `debug`, `info`, `warn`, `error`. |
| `COCON_LOG_FORMAT` | no | `json` | `json` or `text`. |
| `COCON_SHUTDOWN_TIMEOUT` | no | `30s` | Grace period for in-flight requests on shutdown (Go duration). |
| `COCON_WORKER_ID` | no | `<hostname>-<pid>` | Identifies the worker in leases and logs; must be unique per process. |
| `COCON_WORKER_CONCURRENCY` | no | `16` | Node runs a worker executes in parallel (1–1024). |
| `COCON_DATABASE_MAX_CONNS` | no | worker concurrency + 8 | Size of the Postgres connection pool (2–10000). The worker's `LISTEN` uses one extra dedicated connection. |
| `COCON_MASTER_KEY` | no | — | Base64 32-byte key that wraps tenant keys for credentials ([ADR 0018](../decisions/0018-credentials-and-outbound-http.md)). Without it nodes cannot use credentials. Generate with `openssl rand -base64 32`; losing it loses all credentials. The Compose value is a public development key. |
| `COCON_MASTER_KEY_FILE` | no | — | Path of a file containing the master key (alternative to `COCON_MASTER_KEY`, e.g. a Docker/Kubernetes secret). |
| `COCON_HTTP_ALLOWED_CIDRS` | no | — | Comma-separated CIDRs/IPs that nodes may reach although they are internal ranges (e.g. `10.20.0.0/16`). Applies to HTTP and Postgres nodes. |
