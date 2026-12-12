---
title: tracing module
status: current
summary: OpenTelemetry tracing — OTLP/HTTP exporter set up from OTEL_* variables, W3C traceparent stored on executions so node spans on any worker join the execution's trace.
related_code:
  - internal/tracing
---

# tracing

## Responsibility

Sets up OpenTelemetry tracing for `cocon serve` and moves trace context
through the database ([ADR 0020](../../decisions/0020-observability.md)).

## Key files

Package `cocon.xebi.io/internal/tracing`.

- `tracing.go` — `Enabled(getenv)`, `Setup(ctx, role)` (global tracer provider with batching OTLP/HTTP exporter and the W3C propagator; returns the flush/shutdown function), `Traceparent(ctx)`, `WithTraceparent(ctx, tp)`.

Spans are created elsewhere: `internal/engine/runner/spans.go` (`execution.start` in `Engine.Start`/`Retry`, `node <type>` per attempt in the worker) and `otelhttp` around the API handler in `internal/cli/serve.go`; `internal/api` renames the request span to the route pattern.

## Interfaces / contracts

- Enabled when `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` is set and `OTEL_SDK_DISABLED` is not `true`. Otherwise no spans are recorded and `executions.traceparent` stays NULL.
- Resource: `service.name=cocon` (overridable with `OTEL_SERVICE_NAME`), `service.version`, `service.instance.id=<role>-<host>-<pid>`, plus `OTEL_RESOURCE_ATTRIBUTES`.
- Trace shape: request span → `execution.start` → `node <type>` (one per attempt, retries included). A retry execution gets its own trace from its request, with `cocon.execution.retry_of`.
- Span attributes: `cocon.tenant.id`, `cocon.workflow.id`, `cocon.version.id`, `cocon.execution.id`, `cocon.execution.mode`, `cocon.node.id`, `cocon.node.type`, `cocon.node_run.id`, `cocon.node_run.scope`, `cocon.node_run.attempt`, `cocon.node_run.outcome`, `cocon.items.in`, `cocon.items.out`. Attempts with an outcome other than `succeeded`/`cancelled` get the error status.
- Logs: the access log and worker logs add `trace_id` when a span is recorded.

## Gotchas

- Only HTTP/protobuf export is built in; `OTEL_EXPORTER_OTLP_PROTOCOL=grpc` is not supported.
- Long executions (waits, slow nodes) produce traces whose spans arrive over a long time; backends with short trace windows may split them.
- Incoming `traceparent` headers are honoured, so API clients can attach executions to their own traces.
