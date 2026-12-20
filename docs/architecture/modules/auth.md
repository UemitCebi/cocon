---
title: auth module
status: current
summary: Authentication and authorization — argon2id passwords, opaque bearer tokens (sessions, personal API tokens and capability-scoped agent tokens), tenant/project roles as permission strings, and the service behind the user, token, agent token, project and membership endpoints.
related_code:
  - internal/auth
---

# auth

## Responsibility

Implements [ADR 0019](../../decisions/0019-authentication-and-authorization.md) and the agent tokens of [ADR 0029](../../decisions/0029-agent-tokens-and-mcp.md):
who the caller is (tokens, passwords) and what they may do (roles and
permissions), plus the user, token, project and membership operations the
[API](api.md) exposes.

## Key files

Package `cocon.xebi.io/internal/auth`.

- `password.go` — `HashPassword`/`VerifyPassword` (argon2id, PHC string, rehash signal), `ValidatePassword` (12–128 characters), `DefaultArgon2` (64 MiB, t=3, p=4).
- `token.go` — `NewToken` (`ccs_`/`cct_`/`cca_` + 32 random bytes, base64url), `HashToken` (SHA-256), `LooksLikeToken`, `SessionTTL` (24 h).
- `permissions.go` — `Permission` strings, `TenantRole`, `ProjectRole`, `Principal` with `Can` (tenant permissions) and `CanInProject`. `execution:resume` (resume a waiting execution) belongs to the runner role and up. Agent scopes: `Capability` (`invoke`, `diagnose`, `author`, `act`), `AgentScope` (with `ActTypes`, `ActCredentials`), `Principal.Scope`, `IsAgent`, `MayUseWorkflow`, `MayInvoke`, `LimitedToWorkflows`, `MayActWith`.
- `agent.go` — `CreateAgentToken`, `ListAgentTokens`, `RevokeAgentToken`, `AgentToken`, `NewAgentToken`.
- `limiter.go` — in-process fixed-window limiter for failed logins (10 per 15 minutes per tenant and email).
- `service.go` — `Service`: `Login`, `Authenticate`, `Logout`, `Bootstrap`, `BootstrapWith`, `Me`, `ChangePassword`, tokens, users, `CreateProject`, `ListProjects`, `Authorize`, members. Errors: `ErrUnauthenticated`, `ErrInvalidLogin`, `ErrRateLimited`, `ErrForbidden`, `ErrNotFound`, `ErrConflict`, `*InvalidError`.
- `auth_test.go` — unit tests; the HTTP flow is tested in `internal/api/auth_integration_test.go`.

## Interfaces / contracts

- `Authenticate(secret)` resolves a token via `store.AuthenticateToken` (the `SECURITY DEFINER` function `authenticate_token`, owned by `cocon_auth`) and returns a `Principal`; `last_used_at` is updated at most once a minute.
- `Authorize(principal, project, perm)` is the project check for every project-scoped endpoint: `ErrNotFound` when the caller cannot read the project, `ErrForbidden` when it can but lacks `perm`. Tenant owners and admins act as project admin everywhere. `TokenPrincipal(tenant, tokenID)` rebuilds a token's principal as `Authenticate` would now; approved agent requests are replayed with it ([ADR 0031](../../decisions/0031-approval-policies.md)). Once the project is found, `Authorize` calls `audit.SetProject`, so the running request's audit event gets its project ([ADR 0030](../../decisions/0030-audit-log.md)).
- Users: email normalized to lower case and validated; only owners grant or change the owner role or change owners; the tenant keeps at least one enabled owner; nobody disables themselves. Disabling revokes the user's sessions; the token lookup rejects all tokens of disabled users.
- `ChangePassword` needs the current password once one is set and revokes the user's other sessions (the session making the call stays valid).
- **Agent tokens** (ADR 0029):
  - Issued by a person (not by another agent token) for one project, with capabilities and an optional invoke list of the project's workflows (at most 100). The issuer must hold every permission of each capability in the project.
  - `invoke` grants `workflow:read`, `workflow:run`, `execution:read`; `diagnose` grants `workflow:read`, `execution:read`; `author` grants `workflow:read`, `workflow:write`, `execution:read`; `act` grants `execution:read` and `credential:use` ([ADR 0045](../../decisions/0045-crystallization.md)). All include `project:read`.
  - `act` is limited by two lists on the token, `actTypes` (node types, e.g. `http.request@1`) and `actCredentials` (credential names); empty means none, so the issuer lists them. The lists are only accepted with `act` (at most 100 entries each; sorted, without duplicates). `MayActWith(type, credentials)` checks both; people have no lists.
  - `CanInProject` intersects the capabilities with the issuer's current role, so demoting the issuer shrinks the token at once and disabling them blocks it. `Can` (tenant permissions) is always false for agent tokens.
  - `Authorize` answers `ErrNotFound` for every project but the token's own; `ListProjects` returns only that project.
  - An invoke list limits running (`MayInvoke`). It also limits reading (`MayUseWorkflow`) unless the token has `diagnose` or `author`; such tokens are refused project-wide views (`LimitedToWorkflows`).
  - Agent tokens cannot change passwords, manage personal or agent tokens, or list project members.
  - Listing and revoking: project admins see and revoke all of a project's agent tokens, others only their own.
- `BootstrapWith` creates a tenant, its owner (with a password if given) and optionally a first project with the owner as admin, and issues a personal token; it validates the email, password and project name before creating anything and fails if the tenant exists. `Bootstrap` is the same without password and project (used by tests).

## Gotchas

- Argon2id at 64 MiB per hash: concurrent hashing is bounded by a semaphore (number of CPUs, at least 2), so a login burst cannot exhaust memory. Tests use `NewServiceWith` with cheap parameters.
- Unknown users and users without a password are verified against a dummy hash so login timing does not reveal them; all login failures return the same error.
- The login limiter is per process; with several API replicas an attacker gets the limit once per replica.
- `Logout` with a personal token revokes that token.
