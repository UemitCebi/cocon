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
Authorization code requires cocon v0.4.0 or later.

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

## Microsoft Entra ID presets

On main, select **Credentials → Add credential → OAuth2 authorization code**.
Under **Setup**, choose the smallest permission that covers the workflow.
Use a work or school account and a tenant-specific confidential Web app
in the global Microsoft cloud. Register the callback as in the example
below. Configure delegated Microsoft Graph permissions for that app.

| Task | Delegated Graph permission |
|---|---|
| Check the signed-in profile | [User.Read](https://learn.microsoft.com/en-us/graph/api/user-get) |
| Post to a Teams channel | [ChannelMessage.Send](https://learn.microsoft.com/en-us/graph/api/channel-post-messages) |
| Send Outlook mail | [Mail.Send](https://learn.microsoft.com/en-us/graph/api/user-sendmail) |
| Read basic message properties | [Mail.ReadBasic](https://learn.microsoft.com/en-us/graph/api/user-list-messages) |
| Read messages including bodies | [Mail.Read](https://learn.microsoft.com/en-us/graph/api/user-list-messages) |
| Read Drive files | [Files.Read](https://learn.microsoft.com/en-us/graph/api/driveitem-list-children) |
| Write Drive files or use Excel tables | [Files.ReadWrite](https://learn.microsoft.com/en-us/graph/api/table-list) |

Enter the **Directory (tenant) ID** as a GUID, the application (client)
ID and the client secret **value**. Check the generated endpoints, Graph
origin and scopes. Each preset requests `offline_access` and one Graph
permission. Excel table listing also requires write access. Name and save
the credential, then **Connect** and review the consent prompt. Your
organization may require administrator approval.

Reuse a credential for operations within its grant. For a different set
of permissions, choose **Manual OAuth2** and enter the complete configuration.
Switching between manual and preset setup clears the client fields.
Replacing stored values drops the grant, so connect again afterward.
Presets configure credentials only. Use HTTP Request for operations
without a dedicated connector.

## Microsoft Entra ID manual example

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

## Google Workspace

Enable the relevant API in the Google Cloud project, configure consent
and register a Web application with the exact cocon callback above.
Choose **Manual OAuth2** under OAuth2 authorization code. Enter the
client ID and secret, then use these exact endpoints.

| Field | Value |
|---|---|
| Authorization URL | `https://accounts.google.com/o/oauth2/v2/auth` |
| Token URL | `https://oauth2.googleapis.com/token` |

Create one credential per origin. Choose the narrowest applicable scope.

| Service | Resource origin | Scope |
|---|---|---|
| Sheets read | `https://sheets.googleapis.com` | `https://www.googleapis.com/auth/spreadsheets.readonly` |
| Sheets append | `https://sheets.googleapis.com` | `https://www.googleapis.com/auth/spreadsheets` |
| Drive metadata | `https://www.googleapis.com` | `https://www.googleapis.com/auth/drive.metadata.readonly` |
| Gmail read | `https://gmail.googleapis.com` | `https://www.googleapis.com/auth/gmail.readonly` |

Save, verify the redirect URL, then **Connect**. Confirm the provider
origin is `https://accounts.google.com` and review the permissions.
cocon requests [offline consent](https://developers.google.com/identity/protocols/oauth2/web-server)
on each connection. Leave query parameters off the configured URLs.
For the [Google exception](../decisions/0056-google-oauth.md) use the
literal values above, without trailing slashes or explicit ports.

## Troubleshooting

Outside the exact Google configuration the authorization and token endpoints must share an origin. This client
uses S256 PKCE, client credentials in the POST body, a query response and
a bearer token with numeric expires_in. Resource requests cannot redirect.
A missing refresh token means a new connection is required after expiry.

If state expires, login changes, another connection starts or consent
is declined, return to **Credentials** and connect again. The previous
grant survives a declined reconnect. Replacing credential values discards
the old grant. A rejected refresh grant requires reconnecting. Revoke
provider consent separately when retiring a credential. Deleting it from
cocon only removes the local encrypted copy.
