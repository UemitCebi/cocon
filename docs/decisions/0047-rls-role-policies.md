---
title: 0047 Cross-tenant function owners use role policies instead of BYPASSRLS
status: current
related_code:
  - deploy/postgres/roles.psql
  - internal/store/migrations/00028_role_policies.sql
  - internal/store/rolepolicies_test.go
summary: The NOLOGIN roles that own cross-tenant SECURITY DEFINER functions (cocon_queue, cocon_auth) lose BYPASSRLS and instead get explicit permissive RLS policies on exactly the tables their functions touch, FORCE RLS stays on, so installing cocon needs CREATEROLE instead of a superuser and works on managed Postgres (RDS, Aurora, Cloud SQL, AlloyDB, Azure, Neon, Aiven); supersedes the BYPASSRLS parts of ADR 0014 and ADR 0019.
---

# 0047. Cross-tenant function owners use role policies instead of BYPASSRLS

- **Status:** accepted
- **Date:** 2026-12-20 (proposed and accepted the same day)
- **Supersedes in part:** [ADR 0014](0014-job-queue-implementation.md) and [ADR 0019](0019-authentication-and-authorization.md), only where they say the function owners have `BYPASSRLS`. [ADR 0004](0004-multi-tenancy-rls.md) is unchanged.

## Context

Workers claim node runs across tenants, the scheduler finds due schedules,
waits and retention work across tenants, and token lookup runs before a
tenant context exists. ADR 0004 routes this through narrowly scoped
`SECURITY DEFINER` functions. ADR 0014 and ADR 0019 made their owners the
`NOLOGIN BYPASSRLS` roles `cocon_queue` (claim, sweep, queue statistics, webhooks, schedules, waits, error triggers, retention) and `cocon_auth`
(`authenticate_token`), because all tenant tables use `FORCE ROW LEVEL
SECURITY`.

Since PostgreSQL 16, only a superuser or a role that has `BYPASSRLS` itself
may create a role with `BYPASSRLS`. The launch-readiness spike
([launch readiness, finding 2](../reference/launch-readiness.md)) checked
the providers' documentation (December 2026):

| Works today (admin can create `BYPASSRLS` roles) | Fails or very likely fails | No SQL role management at all |
|---|---|---|
| Supabase, DigitalOcean, Crunchy Bridge, Railway, CloudNativePG, Zalando operator, Azure Flexible Server on PG 16+ (check per server) | AWS RDS, Aurora, Google Cloud SQL, AlloyDB, Aiven | Heroku, Fly Managed Postgres |

The admin users of the second column all have `CREATEROLE`. The Helm
chart's "external Postgres" and the one-click templates therefore fail on
the most common managed services, and operators there would be pushed
toward running cocon's app role as a superuser, which is far worse than
either design.

`BYPASSRLS` is also broader than needed: it lifts RLS on every table, in
every database of the cluster, for every function the role owns.

## Decision

1. `cocon_queue` and `cocon_auth` become `NOLOGIN NOBYPASSRLS` (the
   default attributes). `FORCE ROW LEVEL SECURITY` stays on every tenant
   table.
2. For each table that a function of theirs reads or writes, a migration
   adds a permissive policy for that role only, limited to the commands
   the functions use, for example:

   ```sql
   CREATE POLICY queue_claim ON node_runs FOR SELECT TO cocon_queue USING (true);
   CREATE POLICY queue_claim_update ON node_runs FOR UPDATE TO cocon_queue USING (true) WITH CHECK (true);
   CREATE POLICY auth_lookup ON api_tokens FOR SELECT TO cocon_auth USING (true);
   ```

   Tables without such a policy stay invisible to these roles: a new
   table fails closed instead of being covered automatically.
3. The existing `tenant_isolation` policies stay as they are (permissive,
   `TO PUBLIC`). For the function owners they are ORed with the role
   policy; `app_current_tenant()` returns NULL without a tenant context
   (`current_setting(…, true)`), so they add nothing and raise no error.
   No restrictive policies exist; if one is ever added it must be scoped
   `TO cocon_app`, or it would also filter the function owners.
4. `cocon_app` must never be a member of `cocon_queue` or `cocon_auth`
   (policies follow inherited membership). `cocon_owner` keeps membership
   so it can assign function ownership; it is granted `WITH INHERIT FALSE,
   SET TRUE` where the server supports it, so the owner role does not
   inherit the cross-tenant policies either.
5. Installation needs a role with `CREATEROLE` and `CREATE` on the
   database, not a superuser. `01-roles.sql` drops the explicit
   `NOSUPERUSER`/`NOBYPASSRLS` keywords (defaults, and some providers
   reject them from non-superusers) and stops requiring `ALTER SCHEMA
   public OWNER`: cocon's objects move to a schema `cocon` created by
   `cocon_owner`, which sidesteps provider-owned `public` schemas (Azure)
   and the PG 16 `SET` rule for ownership changes. *The schema move is a
   separate migration and can be dropped from this ADR if it proves
   disruptive; the policy change does not depend on it.*
6. Tests guard it:
   - every table with `FORCE ROW LEVEL SECURITY` has `tenant_isolation`,
     and only the tables on an explicit allow-list have `cocon_queue` or
     `cocon_auth` policies (catalog test over `pg_policies`);
   - no role used by cocon has `rolbypassrls` or `rolsuper`;
   - `cocon_app` is not a member of the function owner roles;
   - the existing cross-tenant isolation, queue, chaos and auth tests pass
     unchanged on a database set up by a `CREATEROLE`-only admin (the
     integration tests create one).
7. Existing installations: a migration revokes nothing it cannot
   (`ALTER ROLE … NOBYPASSRLS` needs a superuser), so it adds the policies
   and the deployment guide tells operators to run `ALTER ROLE cocon_queue
   NOBYPASSRLS; ALTER ROLE cocon_auth NOBYPASSRLS;` once as a superuser. Both
   states work; a startup check warns while the attribute is still set.

Heroku and Fly Managed Postgres stay unsupported: they cannot create
roles in SQL, and collapsing the roles into one would remove the
separation between the application and the cross-tenant functions.

## Consequences

- cocon installs on RDS, Aurora, Cloud SQL, AlloyDB, Azure (any version),
  Neon, Aiven and the providers that work today, without a superuser.
- The cross-tenant surface is narrower and explicit: per table and per
  command, visible in `pg_policies`, instead of a cluster-wide attribute.
- Every migration that adds a table a cross-tenant function touches must
  add its policy; the catalog test fails otherwise, and the function then
  sees no rows (fails closed) rather than leaking.
- The function owners need ordinary table privileges (`GRANT SELECT,
  UPDATE …`) because they no longer bypass anything; migrations grant
  them per table, which is again explicit.
- Planning: queries in these functions now go through RLS with a constant
  `true` qualifier; the claim benchmark (`task bench`) must show no
  regression before this is merged.

## Implementation notes (2026-12-20)

Three details changed while implementing; the decision stands.

- **Policies are bound to `current_user`, not `true`:** `USING (current_user
  = 'cocon_queue')` (and `WITH CHECK` for updates). Migrations replace
  functions the definer roles own, which needs `cocon_owner` to *inherit*
  them (`SET` alone is not enough for "must be owner"), so point 4's
  `WITH INHERIT FALSE` is not possible. With the `current_user` condition a
  member that inherits the role gains nothing; the policy holds only inside
  the role's own `SECURITY DEFINER` functions, where `current_user` is the
  role. This also protects against an accidental membership of
  `cocon_app`. `roles.psql` grants plain membership.
- **No schema move:** point 5's `cocon` schema was not needed. The admin
  grants `USAGE, CREATE ON SCHEMA public` to `cocon_owner`, `cocon_queue`
  and `cocon_auth` instead of transferring ownership of `public`, which
  works whenever the admin owns the database (true on the services above).
- **Startup check:** `cocon serve` refuses to run when its own role is a
  superuser or has `BYPASSRLS` (it never should be), besides warning about
  legacy `BYPASSRLS` on the function owners.

Every integration test now runs against a database set up by a
`CREATEROLE`-only admin (`storetest`). `task bench` medians before and
after on the same machine (node runs/s, claim throughput with 1/2/4/8
workers): 652/911/1230/1533 before, 651/905/1223/1544 after, within noise.

## Alternatives considered

- **Keep `BYPASSRLS`, document supported providers:** excludes the most
  common managed services and invites operators to work around it with
  superusers.
- **One owner role for everything (`cocon_owner` owns the functions, with
  a policy for itself):** works even without `CREATEROLE`, but the
  migration role then sees every tenant's rows, and the separation of
  ADR 0014 is lost. Kept only as a possible documented fallback if a
  provider later needs it.
- **Tenant context in the functions (loop over tenants):** a claim across
  N tenants becomes N queries; it breaks the single fair `SKIP LOCKED`
  claim of ADR 0014.
