---
title: 0019 Authentication, API tokens and authorization (slice 1)
status: current
summary: Users belong to one tenant; passwords are argon2id; sessions and personal API tokens are opaque bearer tokens stored as SHA-256 hashes and resolved by a SECURITY DEFINER lookup; tenant and project roles map to permission strings checked in the API layer, RLS stays the tenant boundary.
---

# 0019. Authentication, API tokens and authorization (slice 1)

- **Status:** accepted; the `BYPASSRLS` function owner is superseded by [ADR 0047](0047-rls-role-policies.md) (role policies)
- **Date:** 2026-12-12

## Context

Slice 1 needs a usable API (SPEC §9.5, ENGINE.md §12 step 10): email/password
login, personal API tokens and the access model of [ADR 0011](0011-access-model.md).
There is no UI yet, so the API, the CLI and scripts are the only clients. Row-level
security ([ADR 0004](0004-multi-tenancy-rls.md)) isolates tenants, but a token
must be resolved to its tenant *before* a tenant context exists.

## Decision

**Users and tenants**
- A user belongs to exactly one tenant. The email is unique per tenant
  (case-insensitive). Login takes tenant slug, email and password.
  Accounts spanning several tenants can be added later by linking users.
- `users` and the token table are tenant-scoped with forced RLS, like every
  other tenant table.

**Passwords**
- argon2id (`golang.org/x/crypto/argon2`), stored in PHC string format
  (`$argon2id$v=19$m=65536,t=3,p=4$salt$hash`), so parameters can be raised
  later and old hashes rehashed on the next login. 16-byte random salt.
- Length 12–128 characters, no composition rules (NIST SP 800-63B).
- Login failures return one uniform error. Unknown users are hashed against a
  dummy hash so response times do not reveal which emails exist. Failed logins
  are rate-limited per tenant and email (in-process limiter in slice 1).

**Tokens**
- Two kinds, both opaque bearer tokens (`Authorization: Bearer …`):
  - **Session tokens** (`ccs_…`) from `POST /v1/auth/login`, expiring after
    24 hours, revoked by `POST /v1/auth/logout`.
  - **Personal API tokens** (`cct_…`), created by the user with a name and an
    optional expiry, listed without the secret, revocable.
- 32 random bytes, base64url. Only the SHA-256 hash is stored (the secret has
  full entropy, so a slow hash adds nothing). The secret is shown once.
  The prefixes let secret scanners recognize leaked tokens.
- Token lookup runs through a `SECURITY DEFINER` function
  `authenticate_token(hash)` owned by a new `NOLOGIN BYPASSRLS` role
  `cocon_auth`. It returns tenant, user and token kind only for tokens that
  are not revoked, not expired and belong to an enabled user. `cocon_app` may
  only execute it; everything after that runs in the tenant context.
  `last_used_at` is updated at most once per minute per token.
- Disabling a user or changing the password revokes that user's sessions
  (personal tokens stay valid until revoked; disabling the user blocks them
  through the lookup).
- Cookies, CSRF protection, OIDC, SAML, SCIM and MFA come with the UI or later.

**Authorization**
- Roles from ADR 0011, without groups in slice 1:
  - tenant roles on `users.tenant_role`: `owner`, `admin`, `member`;
  - project roles in `project_members (project_id, user_id, role)`:
    `admin`, `editor`, `runner`, `viewer`.
- Roles map to permission strings in code (`internal/auth`), checked by API
  handlers. Tenant owners and admins act as project admin in every project.
  Whoever creates a project becomes its admin.

  | Permission | viewer | runner | editor | admin |
  |---|:-:|:-:|:-:|:-:|
  | `project:read`, `workflow:read`, `execution:read` | ✓ | ✓ | ✓ | ✓ |
  | `workflow:run`, `execution:cancel`, `execution:retry` | | ✓ | ✓ | ✓ |
  | `workflow:write`, `workflow:publish`, `credential:use`, `credential:write` | | | ✓ | ✓ |
  | `project:manage` (members, rename, delete) | | | | ✓ |

  Tenant permissions: `user:manage` and `project:create` for owner and admin;
  `project:create` also for member; `tenant:manage` for owner only.
- Missing or invalid authentication is `401` with `WWW-Authenticate: Bearer`;
  missing permission is `403`; resources in projects the user cannot read are
  `404`, so their existence is not revealed.
- RLS remains the tenant boundary only. Project-level checks live in the API
  layer: one place, testable without a database, and the worker (which has no
  user) is unaffected.

**Bootstrap**
- `cocon admin bootstrap --tenant <slug> --email <email>` creates a tenant and
  its owner without a password and prints a personal API token (24 h expiry)
  once. The owner then sets a password through the API. The command refuses to
  run if the tenant already exists.

## Consequences

- No external identity provider or session store is needed; everything lives
  in Postgres, in line with [ADR 0003](0003-postgres-only-infrastructure.md).
- Every authenticated request costs one indexed lookup. Caching can come later
  if it matters.
- A second `BYPASSRLS` function owner widens the trusted surface slightly; it
  exposes one fixed query and nothing else.
- Users who need several tenants need several accounts until users can be linked.
- The in-process login limiter does not share state between API replicas;
  a Postgres-backed limiter can replace it when several API processes run.

## Alternatives considered

- **Global users with tenant memberships:** fits SaaS with consultants in many
  tenants, but login, token lookup and RLS all need a cross-tenant identity
  table. Deferred until there is demand.
- **JWTs:** no revocation without a deny-list, and key rotation to manage. An
  opaque token plus a lookup is simpler and revocable.
- **Token hashes with argon2/bcrypt:** pointless for 256-bit random secrets
  and costly per request.
- **Token format embedding the tenant ID** (to resolve the tenant without
  BYPASSRLS): leaks the tenant ID in every token and still needs a lookup.
- **Project checks in RLS** (policy per membership): harder to test, slower
  queries, and the worker would need a user identity.
