---
title: 0004 Multi-tenancy with shared schema and row-level security
status: current
summary: All tenants share one database and schema; every tenant-scoped table has tenant_id and is protected by Postgres RLS.
---

# 0004. Multi-tenancy with shared schema and row-level security

- **Status:** accepted
- **Date:** 2026-12-11

## Context

Separate customers (tenants) will run on one installation. Isolation must hold even when application code has bugs.

## Decision

We will use a shared database and shared schema. Every tenant-scoped table carries `tenant_id` and has a row-level security policy `tenant_id = current_setting('app.tenant_id')::uuid`. The application sets `SET LOCAL app.tenant_id` per transaction and connects with a role that does not bypass RLS. Cross-tenant operations (job claiming) go through narrowly scoped `SECURITY DEFINER` functions. Per-tenant quotas protect against noisy neighbours. Large or regulated tenants can later get a dedicated database with the same schema via a routing table.

## Consequences

- Isolation is enforced in the database: defense in depth.
- Every query must run inside a tenant-scoped transaction; this needs helpers and tests (cross-tenant access tests in CI).
- RLS adds small planning overhead and requires `tenant_id` in indexes.

## Alternatives considered

- **Schema per tenant** — migrations multiply, connection pooling suffers.
- **Database per tenant** — strongest isolation, highest operating cost; kept as a later option for individual tenants.
