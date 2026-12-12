---
title: 0020 Observability — Prometheus metrics, OTel traces, structured logs
status: current
summary: Metrics use prometheus/client_golang on a separate listener (default 127.0.0.1:9464) with low-cardinality labels (tenant only on queue gauges); queue gauges come from a SECURITY DEFINER queue_stats() at scrape time; per-run metrics are stored in node_runs.metrics; traces use OpenTelemetry with OTLP export, off by default, joined across workers by a traceparent stored on the execution.
---

# 0020. Observability — Prometheus metrics, OTel traces, structured logs

- **Status:** accepted
- **Date:** 2026-12-12

## Context

ENGINE.md §10 sketches traces per execution, queue and node metrics and
structured logs; SPEC lists "OpenTelemetry traces, Prometheus metrics". Slice 1
had only `slog` logs. An operator needs to see queue backlog per tenant, node
latency and failures by type, lease expiries (crashed workers) and API
latency, without exposing tenant data and without letting user input create
unbounded label values.

## Decision

**Metrics**
- `prometheus/client_golang` directly, not the OpenTelemetry metrics SDK:
  fewer dependencies, the exposition format is what operators scrape anyway.
- Served at `GET /metrics` on its own listener, `COCON_METRICS_ADDR`
  (default `127.0.0.1:9464`, `off` disables it), never on the public API port:
  the queue gauges name tenant IDs and the endpoint has no authentication.
- Low cardinality: only the queue gauges carry `tenant_id` (bounded by the
  number of tenants). Node metrics are labelled by node type and outcome; HTTP
  metrics by method, ServeMux route pattern and status code (unmatched paths
  are `unmatched`). No workflow, execution or user labels.
- Queue depth and age are computed at scrape time by `queue_stats()`, a
  `SECURITY DEFINER` function owned by `cocon_queue` (like the claim function)
  that returns counts per tenant only; results are cached for 5 s.
- Workers and the sweeper report through a `runner.Observer` interface, so the
  engine does not depend on Prometheus.
- Per-run measurements (items in/out, output bytes, duration of the last
  attempt) are stored in `node_runs.metrics` and shown in node run summaries.

**Traces**
- OpenTelemetry with the OTLP exporter, enabled only when
  `OTEL_EXPORTER_OTLP_ENDPOINT` is set.
- The trace context is stored on the execution row (`traceparent`), so spans
  of one execution join one trace although its nodes run on different workers
  and at different times. The span that creates the execution
  (`execution.start`, a child of the API request) is stored; one span per node
  attempt (`node <type>`) is its child; HTTP spans via `otelhttp`, renamed to
  the route pattern. Span attributes carry IDs, node type, outcome and item
  counts — never item data or parameters.
- Outbound node requests are not instrumented and carry no trace headers:
  trace IDs are not leaked to third-party services.
- Only OTLP over HTTP/protobuf (no gRPC dependency); the standard `OTEL_*`
  variables configure endpoint, headers, sampling and resource.

**Logs**
- `slog` (JSON by default) with `tenant_id`, `execution_id`, `node_id` and
  `node_run_id` on everything a worker logs about a run; the access log
  includes the route pattern.

## Consequences

- One more listener per process. Several processes on one host need distinct
  `COCON_METRICS_ADDR` values; in containers it must listen on `0.0.0.0` to be
  scraped and should not be published publicly.
- Queue metrics cost one aggregate query over queued and running runs per
  5 s, regardless of scrape frequency.
- Dashboards and alerts are not part of the repository yet.
