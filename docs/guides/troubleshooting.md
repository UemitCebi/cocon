---
title: Troubleshooting
status: current
summary: Common failures of a cocon installation — symptom, cause, fix.
related_code:
  - internal/store/store.go
  - internal/credential/vault.go
  - internal/netguard/netguard.go
---

# Troubleshooting

Symptom → cause → fix, for operators. Grow it from real incidents. Day-2
operations (alerts and their first responses) are in the
[operations guide](operations.md#monitoring).

| Symptom | Cause | Fix |
|---|---|---|
| Process exits: "database schema is out of date (run `cocon migrate up`)" | the new version started before migrations | run the migration step (it runs automatically in all three bundles; check its logs) |
| Process exits: "the database role bypasses row-level security" | `COCON_DATABASE_URL` uses a superuser, the owner or a `BYPASSRLS` role | connect as `cocon_app` |
| API 503 `credentials_unavailable` | no master key configured | set `COCON_MASTER_KEY_FILE` and restart |
| "tenant key is wrapped by master key mk_…, configured is mk_…" | wrong key, or a backup from before a rotation | configure the key the data was written with (the `.old` file), or set it as `COCON_MASTER_KEY_PREVIOUS` and run `cocon admin rotate-master-key` |
| Node error "netguard: destination not allowed: … is private" | the node calls an internal address | allow exactly that range with `COCON_HTTP_ALLOWED_CIDRS` if intended |
| Webhook returns 413 / 429 | body over `COCON_WEBHOOK_MAX_BODY` / over the rate limit | raise the limit or the trigger's `rateLimitPerMinute` |
| Runs stay `running` after a worker died | the lease has not expired yet | they are requeued (or marked interrupted) within `COCON_WORKER_LEASE` plus `COCON_SWEEP_INTERVAL` by a scheduler; make sure one runs |
| Schedules do not fire | no scheduler process | run `--role=scheduler` (or `all`) |
| Links in the UI or MCP point to the wrong host | `COCON_PUBLIC_URL` | set it to the public `https://` address |
| "too many connections" from Postgres | pools across processes exceed `max_connections` | lower `COCON_DATABASE_MAX_CONNS`, or raise the server limit |

