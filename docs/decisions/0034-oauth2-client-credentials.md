---
title: 0034 OAuth2 client credentials in the HTTP Request node
status: current
summary: A credential type oauth2ClientCredentials (token URL, client ID and secret, optional scope, audience and client authentication style) lets the HTTP Request node call APIs that use the OAuth2 client credentials grant. The node fetches the token itself through the same network-guarded client, caches it per process by credential ID and a hash of its fields, renews it shortly before it expires, shares one fetch between concurrent runs, and drops it when the API answers 401, making that error retryable. Token endpoint errors are permanent for 4xx and retryable for 429 and 5xx; tokens and secrets never appear in items or errors. The implementation is our own (about 200 lines), not golang.org/x/oauth2.
---

# 0034. OAuth2 client credentials in the HTTP Request node

- **Status:** accepted
- **Date:** 2026-12-15

## Context

Most business APIs that a sync talks to, machine to machine, use the OAuth2
client credentials grant (RFC 6749 §4.4): the client exchanges an ID and a
secret for a short-lived access token at a token URL, then sends the token as
a bearer token. Today an agent can only use static credentials (Basic,
bearer, header, query), so it cannot call these APIs at all. This is the
first item after the slice 4 MVP (SPEC §4.5, 4d). The authorization-code
flow, where a person signs in (Microsoft 365), is a different problem and
stays in slice 5.

## Decision

- **Credential type `oauth2ClientCredentials`** with `tokenUrl`, `clientId`,
  `clientSecret` (secret), and optional `scope` (space-separated),
  `audience` (Auth0 and similar) and `clientAuth`: `basic` (the default, RFC
  6749 §2.3.1 with form-encoded parts) or `body` (`client_id` and
  `client_secret` in the form). It goes into the HTTP Request node's `auth`
  slot like the static types.
- **The node fetches the token** through its own HTTP client, so the token
  URL passes the same network policy as every other request
  ([ADR 0018](0018-credentials-and-outbound-http.md)). It must be https,
  except on loopback addresses (tests, local development).
- **Caching:** per process, keyed by credential ID and a hash of all fields,
  so an edited credential (a rotated secret) never reuses an old token.
  Renewal happens 30 seconds before `expires_in` (or at half the lifetime,
  if that is later); without `expires_in` a token is kept 5 minutes.
  Concurrent runs that need the same token share one fetch. Tokens are not
  stored in the database: they are cheap to fetch, and not storing them
  keeps them out of backups and away from other tenants.
- **A 401 from the API** drops the cached token and makes the error
  retryable, so a node with a retry policy fetches a new token on the next
  attempt. The node does not resend by itself: request bodies may be
  streams, and the retry policy already decides how often to try.
- **Errors:** token endpoint 4xx (wrong client or scope) fail permanently
  with the OAuth2 `error` and up to 200 characters of `error_description`;
  408, 429, 5xx and transport errors are retryable; a blocked destination is
  permanent. Only `bearer` tokens are accepted. Tokens and secrets never
  appear in items, errors or logs.
- **Own implementation.** `golang.org/x/oauth2` would fetch and cache tokens
  too, but its errors do not map to our retryable/permanent split, its cache
  lives in a token source per credential that we would have to manage anyway,
  and audience support needs extra parameters. Our version is about 200
  lines with nothing hidden.

## Consequences

- Agents can sync from APIs behind OAuth2 client credentials with the same
  HTTP Request node, pagination and state; the credential is created by a
  person and referenced by name.
- Each worker process fetches its own token: with N workers a token
  endpoint sees up to N fetches per token lifetime, which providers allow.
- Declarative nodes ([ADR 0025](0025-declarative-nodes.md)) do not use this
  type yet; they get it when a declarative node needs it.
