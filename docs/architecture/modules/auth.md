---
title: auth module
status: current
summary: Authentication and authorization — argon2id passwords, opaque bearer tokens (sessions and personal API tokens), tenant/project roles as permission strings, and the service behind the user, token, project and membership endpoints.
related_code:
  - internal/auth
---

# auth

## Responsibility

Implements [ADR 0019](../../decisions/0019-authentication-and-authorization.md):
who the caller is (tokens, passwords) and what they may do (roles and
permissions), plus the user, token, project and membership operations the
[API](api.md) exposes.

## Key files

Package `cocon.xebi.io/internal/auth`.

- `password.go` — `HashPassword`/`VerifyPassword` (argon2id, PHC string, rehash signal), `ValidatePassword` (12–128 characters), `DefaultArgon2` (64 MiB, t=3, p=4).
- `token.go` — `NewToken` (`ccs_`/`cct_` + 32 random bytes, base64url), `HashToken` (SHA-256), `LooksLikeToken`, `SessionTTL` (24 h).
- `permissions.go` — `Permission` strings, `TenantRole`, `ProjectRole`, `Principal` with `Can` (tenant permissions) and `CanInProject`. `execution:resume` (resume a waiting execution) belongs to the runner role and up.
- `limiter.go` — in-process fixed-window limiter for failed logins (10 per 15 minutes per tenant and email).
- `service.go` — `Service`: `Login`, `Authenticate`, `Logout`, `Bootstrap`, `Me`, `ChangePassword`, tokens, users, `CreateProject`, `ListProjects`, `Authorize`, members. Errors: `ErrUnauthenticated`, `ErrInvalidLogin`, `ErrRateLimited`, `ErrForbidden`, `ErrNotFound`, `ErrConflict`, `*InvalidError`.
- `auth_test.go` — unit tests; the HTTP flow is tested in `internal/api/auth_integration_test.go`.

## Interfaces / contracts

- `Authenticate(secret)` resolves a token via `store.AuthenticateToken` (the `SECURITY DEFINER` function `authenticate_token`, owned by `cocon_auth`) and returns a `Principal`; `last_used_at` is updated at most once a minute.
- `Authorize(principal, project, perm)` is the project check for every project-scoped endpoint: `ErrNotFound` when the caller cannot read the project, `ErrForbidden` when it can but lacks `perm`. Tenant owners and admins act as project admin everywhere.
- Users: email normalized to lower case and validated; only owners grant or change the owner role or change owners; the tenant keeps at least one enabled owner; nobody disables themselves. Disabling revokes the user's sessions; the token lookup rejects all tokens of disabled users.
- `ChangePassword` needs the current password once one is set and revokes the user's other sessions (the session making the call stays valid).
- `Bootstrap` creates a tenant, its owner without a password and a personal token; it fails if the tenant exists.

## Gotchas

- Argon2id at 64 MiB per hash: concurrent hashing is bounded by a semaphore (number of CPUs, at least 2), so a login burst cannot exhaust memory. Tests use `NewServiceWith` with cheap parameters.
- Unknown users and users without a password are verified against a dummy hash so login timing does not reveal them; all login failures return the same error.
- The login limiter is per process; with several API replicas an attacker gets the limit once per replica.
- `Logout` with a personal token revokes that token.
