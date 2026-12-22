---
title: Connect a delegated OAuth2 credential
status: current
summary: Configure a confidential client, authorize through the review UI, use the HTTP Request node and troubleshoot refresh.
related_code:
  - internal/api/oauth.go
  - internal/credential/oauth.go
  - web/src/lib/Credentials.svelte
---

# Connect a delegated OAuth2 credential

Use this flow when a person grants a project permission to use an API.
For machine identities see [client credentials](../decisions/0034-oauth2-client-credentials.md).
Authorization code is available in builds from main after v0.3.0.

## Before signing in

Set `COCON_PUBLIC_URL` to the HTTPS origin people use to open cocon.
Use the same value and master key across replicas. Exclude query strings
and cookies from proxy logs, especially for the callback. Allow outbound
HTTPS from both API and worker processes to the token endpoint. Keep
the HTTP network guard enabled. Plain HTTP is for local loopback tests.

Only connect credentials whose configuration and provider you trust.
An editor can change a credential. The grant can be used by workflows
and by authorized agents within this project. Scope the provider
permissions and agent access accordingly.

## Microsoft Entra ID example

This is a manual smoke test for the generic HTTP node. The Microsoft
365 connectors belong to milestone 8. CI uses a local fake provider.

1. Register a confidential **Web** application. Add the exact redirect URI
   `https://cocon.example.com/v1/oauth2/callback` with your own host.
   Create a client secret and grant delegated Graph User.Read access.
2. Sign in to cocon with a project editor or admin account. Open
   **Credentials → Add credential → OAuth2 authorization code**.
3. Enter the client ID and secret and the following values. Replace
   `TENANT` with the Entra directory ID.

| Field | Value |
|---|---|
| Name | graph-reader |
| Authorization URL | `https://login.microsoftonline.com/TENANT/oauth2/v2.0/authorize` |
| Token URL | `https://login.microsoftonline.com/TENANT/oauth2/v2.0/token` |
| Scopes | `offline_access https://graph.microsoft.com/User.Read` |
| Resource origin | `https://graph.microsoft.com` |

4. Save, expand **Redirect URL** and check the registered value. Select
   **Connect**, check the provider origin and complete consent in the
   same tab. Look for **Connected**.
5. In a workflow, use `http.request@1` with a GET to
   `https://graph.microsoft.com/v1.0/me?$select=id` and credential
   `{"auth":{"name":"graph-reader"}}`. Review the returned ID. Execution
   outputs may contain personal data, so limit retention and access.

See Microsoft's [authorization code flow](https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-auth-code-flow)
and [Get a user](https://learn.microsoft.com/en-us/graph/api/user-get).

## Troubleshooting

The authorization and token endpoints must share an origin. This client
uses S256 PKCE, client credentials in the POST body, a query response and
a bearer token with numeric expires_in. Resource requests cannot redirect.
A missing refresh token means a new connection is required after expiry.

If state expires, login changes, another connection starts or consent
is declined, return to **Credentials** and connect again. The previous
grant survives a declined reconnect. Replacing credential values discards
the old grant. A rejected refresh grant requires reconnecting. Revoke
provider consent separately when retiring a credential. Deleting it from
cocon only removes the local encrypted copy.
