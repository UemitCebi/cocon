---
title: store module
status: current
summary: Postgres access — connection pool, tenant-scoped transactions with RLS, embedded migrations, sqlc queries.
related_code:
  - internal/store
  - deploy/postgres/init
  - sqlc.yaml
---

# store

## Responsibility

All database access. Owns the connection pool, the tenant-scoped transaction
helper that makes row-level security work ([ADR 0004](../../decisions/0004-multi-tenancy-rls.md)),
the embedded goose migrations and the sqlc-generated query layer. It does
**not** contain business rules; callers (API, engine) decide what to query.

## Key files

Package `github.com/UemitCebi/cocon/internal/store`; generated queries in `…/internal/store/sqlcgen`.


- `store.go` — `Open`, `Store.InTenant` (sets `app.tenant_id` for the transaction), `Store.Admin` (no tenant, for installation-level tables).
- `migrate.go` — `Migrator` over embedded `migrations/*.sql` (goose provider API).
- `migrations/` — SQL migrations, numbered `NNNNN_name.sql`, with `-- +goose Up/Down`.
- `queries/` — SQL for sqlc; `sqlcgen/` is generated (`task generate`), never edit it.
- `deploy/postgres/init/01-roles.sql` — creates the `cocon_app` role (also used by integration tests).

## Interfaces / contracts

- Two database roles: the **owner** (runs migrations, owns tables) and **`cocon_app`** (the application; `NOBYPASSRLS`, not superuser). The app must never connect as the owner or a superuser — RLS would be bypassed.
- Every tenant-scoped table: `tenant_id uuid NOT NULL`, `ENABLE` + `FORCE ROW LEVEL SECURITY`, policy `tenant_id = app_current_tenant()` for `USING` and `WITH CHECK`.
- `app_current_tenant()` returns NULL when no tenant is set, so queries outside `InTenant` see no tenant rows.
- Migration 00001 sets default privileges so tables created by the owner are granted to `cocon_app` automatically.

## Gotchas

- The `cocon_app` role must exist **before** migrating (the init script creates it in Compose and tests).
- `set_config(..., true)` is transaction-local; pooled connections never leak tenant context across requests.
- Superusers bypass RLS even with `FORCE` — never use one as the app role.
- Close the `Migrator` explicitly (`defer func() { _ = m.Close() }()`); it holds its own `database/sql` connection separate from the pgx pool.
