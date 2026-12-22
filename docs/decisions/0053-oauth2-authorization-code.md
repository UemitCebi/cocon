---
title: 0053 OAuth2 authorization code
status: current
summary: Connect a project credential with an authenticated browser session, single-use state and S256 PKCE, then rotate encrypted tokens under a Postgres row lock.
---

# 0053. OAuth2 authorization code

- **Status:** accepted
- **Date:** 2026-12-22

## Context

[ADR 0034](0034-oauth2-client-credentials.md) covers machine identities.
Delegated access needs consent from a person and a durable grant shared by
all workers. An agent must never receive the grant or choose where it goes.

## Decision

Add `oauth2AuthorizationCode` for the HTTP Request auth slot. A person
configures the authorization and token endpoints, client ID and secret,
scopes and one resource origin. Require HTTPS except for loopback testing.
Require authorization and token endpoints on one origin. The operator
registers exactly `COCON_PUBLIC_URL` plus `/v1/oauth2/callback`. Never
derive it from request headers. Use confidential client authentication
in the token request body and S256 PKCE.

Start and finish are audited /v1 POSTs requiring the same login session
and credential write access. Generate independent random state and verifier
values. Seal the pending transaction inside the credential for five minutes,
bound to tenant, project, credential, session, user and callback. Replacing
the configuration removes the pending transaction and grant. Only the
latest attempt may finish. Keep the credential ID in the initiating tab.

The public callback performs no authorized operation. It hands the code
and state to the finish endpoint in a short-lived HttpOnly, SameSite
cookie scoped to the OAuth API and redirects to a fixed UI location. Use
Secure on HTTPS. This cookie never authenticates API calls. Exchange only
after checking the session, expiry and state against the locked row.
Consume the transaction on denial or exchange failure too. Suppress query
strings in access logs and never expose provider error descriptions.

Use the [ADR 0018](0018-credentials-and-outbound-http.md) vault for the
access token, expiry and refresh token. Keep grants outside the editable
field catalog. Resolve only for the workflow's project. Serialize changes
with SELECT FOR UPDATE, re-read after locking and atomically seal rotated
refresh tokens. Keep the prior refresh token if the provider omits a new
one. Bound network waits while holding the lock. Refresh shortly before
expiry. An invalid grant requires reconnecting. Use netguard for all
server requests, forbid token redirects and restrict bearer delivery to
the configured resource origin. Never automatically replay a request with
possible side effects.

Prove the flow with a local fake provider and document Microsoft Entra ID
with Graph and offline_access as the first real provider (D17). Connectors
remain milestone 8. Follow [RFC 9700](https://www.rfc-editor.org/rfc/rfc9700.html).

## Consequences

The UI and API must share the configured public origin. A browser can
finish one redirect at a time. A slow token service can delay calls using
the same grant. A crash between remote rotation and local commit may
require reconnection. Operators must exclude callback queries and cookie
headers from proxy logs. Consent grants access within the configured
origin, so use narrow provider scopes.

## Alternatives considered

Per-process refresh caches race when the provider rotates tokens. An
unauthenticated callback that persists the grant cannot recheck the
initiating session. Returning the code to application JavaScript would
make it available to client instrumentation.

## Implementation notes

The handoff expires in five minutes and contains only state and the
authorization response. The encrypted verifier stays in Postgres. Initial
issuance, refresh rotation and denial are exercised in `web/tests/oauth.spec.ts`.
Vault tests cover replay, configuration replacement and identity binding.
