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
(spec-first: change the contract, then the handlers). Besides the operational
endpoints it serves authentication, users, tokens, projects and memberships;
workflows, executions and credentials follow (ENGINE.md step 10c).

## Key files

Package `cocon.xebi.io/internal/api`.


- `internal/api/server.go` — `NewHandler(log, Deps{DB, Auth})` (stdlib `net/http` routing with method patterns), operational endpoints, access log and panic recovery middleware. Without `Deps.Auth` only the operational endpoints are served.
- `internal/api/auth.go` — bearer middleware (`authed`), error mapping, strict JSON decoding, the `/v1` auth, user, token, project and member handlers; `routes()` lists them.
- `internal/api/contract_test.go` — the served routes must equal the operations in `api/openapi.yaml`, and only the operational endpoints and login may be public.
- `internal/api/auth_integration_test.go` — the whole auth flow over HTTP against Postgres.
- `api/openapi.yaml` — OpenAPI 3.0.3 contract (global `bearer` security; public operations set `security: []`).

## Interfaces / contracts

| Endpoint | Purpose |
|---|---|
| `GET /healthz` | liveness, no dependencies checked |
| `GET /readyz` | readiness, pings Postgres (503 when unavailable) |
| `GET /v1/version` | build version and commit |
| `POST /v1/auth/login` | tenant + email + password → session token (public) |
| `POST /v1/auth/logout` | revoke the calling token |
| `GET /v1/me`, `PUT /v1/me/password` | the caller; set password |
| `GET`/`POST /v1/me/tokens`, `DELETE /v1/me/tokens/{id}` | personal API tokens |
| `GET`/`POST /v1/users`, `PATCH /v1/users/{id}` | user management (`user:manage`) |
| `GET`/`POST /v1/projects` | readable projects with the caller's role; create (creator becomes admin) |
| `GET /v1/projects/{id}/members`, `PUT`/`DELETE /v1/projects/{id}/members/{userId}` | memberships (`project:read` / `project:manage`) |

- Authentication: `Authorization: Bearer <ccs_…|cct_…>` ([auth](auth.md), [ADR 0019](../../decisions/0019-authentication-and-authorization.md)).
- Errors: `{"code", "message"}` with `invalid` (400), `unauthenticated` / `invalid_login` (401, with `WWW-Authenticate`), `forbidden` (403), `not_found` (404, also for projects the caller cannot read and malformed IDs), `conflict` (409), `rate_limited` (429, `Retry-After`), `internal` (500, logged).
- Request bodies: JSON, at most 1 MiB, unknown fields rejected. Lists are `{"items": […]}`. Responses carrying secrets set `Cache-Control: no-store`.
## Gotchas

- OpenAPI 3.0.3, not 3.1, until code generation is chosen (oapi-codegen's 3.1 support is partial).
- Handler tests build requests with `httptest.NewRequestWithContext(t.Context(), …)`; the `noctx` linter rejects context-less requests.
