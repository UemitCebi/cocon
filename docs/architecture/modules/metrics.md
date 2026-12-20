---
title: metrics module
status: current
summary: Prometheus metrics — worker, sweeper and HTTP observers, queue gauges per tenant from queue_stats(), the /metrics listener.
related_code:
  - internal/metrics
---

# metrics

## Responsibility

Exposes Prometheus metrics for an operator ([ADR 0020](../../decisions/0020-observability.md), ENGINE.md §10).

## Key files

Package `cocon.xebi.io/internal/metrics`.

- `metrics.go` — `New(queue, cacheFor, log)`, `Metrics` (implements `runner.Observer` and `api.HTTPObserver`), `Handler`, `Serve(ctx, addr, log)` (also answers `GET /healthz` with 200, the liveness probe for worker and scheduler processes, which have no API listener; it does not touch the database), the scrape-time queue collector.

## Interfaces / contracts

| Metric | Type | Labels |
|--------|------|--------|
| `cocon_claim_duration_seconds` | histogram | — |
| `cocon_claimed_node_runs_total`, `cocon_claim_errors_total` | counter | — |
| `cocon_node_run_duration_seconds` | histogram (time in node code per attempt) | `node_type`, `outcome` (`succeeded`, `failed`, `error_output`, `retrying`, `cancelled`, `lease_lost`, `error`) |
| `cocon_lease_expiries_total` | counter | `status` (`queued` = requeued, `interrupted`) |
| `cocon_http_request_duration_seconds` | histogram | `method`, `route` (ServeMux pattern or `unmatched`), `code` |
| `cocon_queue_node_runs` | gauge | `tenant_id`, `state` (`ready`, `delayed`, `running`) |
| `cocon_queue_oldest_ready_age_seconds` | gauge | `tenant_id` |
| `cocon_queue_stats_up` | gauge | — |
| `cocon_build_info` | gauge | `version`, `commit` |

Plus the standard `go_*` and `process_*` collectors.

- Queue gauges come from `store.QueueStats` (`queue_stats()`), queried at most once per 5 s; on error the gauges are omitted and `cocon_queue_stats_up` is 0.
- `cocon serve` creates one `Metrics` per process, installs it with `Engine.SetObserver` and `api.Deps.HTTP`, and serves it on `COCON_METRICS_ADDR` (default `127.0.0.1:9464`, `off` disables).

## Gotchas

- Failures by node type are `cocon_node_run_duration_seconds_count{outcome="failed"}`; there is no separate counter.
- Labels must stay bounded: never add workflow, execution or user IDs, and never raw paths.
- Renaming or removing a metric breaks the shipped dashboard and alerts (`deploy/monitoring`, the chart's copy in `deploy/helm/cocon/files/`); `test/monitoring/check.sh` parses them, but only a review catches a renamed series. Update both, and add a promtool test case for a new alert.
