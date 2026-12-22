---
title: 0056 Google Workspace delegated OAuth2
status: current
summary: Permit one exact Google authorization and token endpoint pair for three Workspace resource origins and request offline consent.
related_code:
  - internal/credential/oauth.go
---

# 0056. Google Workspace delegated OAuth2

- **Status:** accepted
- **Date:** 2026-12-22

## Context

[ADR 0053](0053-oauth2-authorization-code.md) requires authorization
and token endpoints on one origin. [Google's web server flow](https://developers.google.com/identity/protocols/oauth2/web-server)
uses two origins and requires offline access for durable grants.

## Decision

Supersede only the same-origin requirement for this exact configuration.

- Authorization URL `https://accounts.google.com/o/oauth2/v2/auth`
- Token URL `https://oauth2.googleapis.com/token`
- One resource origin from `https://sheets.googleapis.com`,
  `https://www.googleapis.com` or `https://gmail.googleapis.com`

Match all three strings literally. Add `access_type=offline` and
`prompt=consent` on explicit connect and reconnect for that configuration.
Keep all other provider pairs subject to the same-origin rule. Keep PKCE,
single-use state, project isolation, secret storage, refresh locking,
netguard and the redirect prohibition unchanged. Each credential still
authorizes bearer delivery to just one origin.

## Consequences

Each service needs a separate credential. The Drive host also serves
other Google APIs. Limit consent scopes and agent access accordingly.
New hosts or endpoint changes require review. No database changes.

## Alternatives considered

Allowing arbitrary pairs could redirect token exchanges to an unrelated
host. A Google domain suffix rule would trust more services than required.
