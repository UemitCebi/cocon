---
title: 0054 Delegated OAuth2 and next URLs in declarative nodes
status: current
summary: Built-in definitions can reference a shared delegated grant and follow bounded same-origin GET links.
---

# 0054. Delegated OAuth2 and next URLs in declarative nodes

- **Status:** accepted
- **Date:** 2026-12-22

## Context

Microsoft Graph returns complete page URLs and sometimes acknowledges a
write with an empty body. [ADR 0025](0025-declarative-nodes.md) covers
query cursors and credentials defined by the connector. Delegated grants
already have a vault-managed lifecycle under
[ADR 0053](0053-oauth2-authorization-code.md).

## Decision

Extend embedded format 1 with a reference to the existing
`oauth2AuthorizationCode` type. Only the type name belongs in a definition.
Share the HTTP node's origin and token checks. Apply the grant on each
request after templating, block redirects, and reject responses containing
the bearer token before mapping items or errors. Keep refresh in the vault.

For GET operations, allow a `pagination.nextUrl` expression instead of a
query cursor. Follow absolute links on the original scheme and host,
including port. Reject user information, fragments, redirects, cycles
and a continuation beyond the page cap. Preserve the provider query.
An absent, null or empty link ends paging. Existing cursor rules stand.

Use the existing response expression to map an empty success to an
explicit receipt when appropriate. Keep the default of zero items for
a null body. A 202 receipt indicates acceptance only.

## Consequences

Connectors share credential registration and refresh across workers.
Incomplete URL scans fail the item, so workflows cannot advance a
watermark on silently truncated results. A retry starts at page one.
The engine's node-level idempotency and retry policies stay unchanged.

## Alternatives considered

Parsing provider URLs into cursors risks changing opaque query data.
Separate Go clients for simple JSON operations would duplicate auth and
paging checks. Binary and multi-request operations remain in Go.
