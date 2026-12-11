---
title: api module
status: current
summary: HTTP API — handlers, middleware and the OpenAPI contract.
related_code:
  - internal/api
  - api/openapi.yaml
---

# api

## Responsibility

Serves the public HTTP API. The contract lives in `api/openapi.yaml`
(spec-first: change the contract, then the handlers). Slice 0 provides only
operational endpoints; tenant-scoped `/v1` resources follow in slice 1.

## Key files

Package `github.com/UemitCebi/cocon/internal/api`.


- `internal/api/server.go` — `NewHandler` (stdlib `net/http` routing with method patterns), access log and panic recovery middleware.
- `api/openapi.yaml` — OpenAPI 3.0.3 contract.

## Interfaces / contracts

| Endpoint | Purpose |
|---|---|
| `GET /healthz` | liveness, no dependencies checked |
| `GET /readyz` | readiness, pings Postgres (503 when unavailable) |
| `GET /v1/version` | build version and commit |

## Gotchas

- OpenAPI 3.0.3, not 3.1, until code generation is chosen (oapi-codegen's 3.1 support is partial).
- Handler tests build requests with `httptest.NewRequestWithContext(t.Context(), …)`; the `noctx` linter rejects context-less requests.
