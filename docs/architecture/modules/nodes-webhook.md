---
title: nodes/webhook module
status: current
summary: Webhook trigger and Respond to Webhook node types, the webhookHmac credential type, request authentication (header, basic, HMAC plain and Stripe-style) and request → trigger item.
related_code:
  - internal/nodes/webhook
---

# nodes/webhook

## Responsibility

The node types and request-side helpers of webhooks
([ADR 0023](../../decisions/0023-triggers-and-durable-waits.md)). The API's
webhook endpoint uses `Authenticate` and `Item`; registrations are read by
the [trigger](trigger.md) module.

## Key files

Package `cocon.xebi.io/internal/nodes/webhook`.

- `webhook.go` — `Trigger` (`core.webhookTrigger@1`), `Respond` (`core.respondToWebhook@1`), `CredentialTypes()` (`webhookHmac`), `AuthTypes`, `Authenticate`, `Item`.
- `webhook_test.go` — every authentication variant (including timestamp tolerance), item building (JSON with big numbers, forms, text, binary), Respond modes.

## Interfaces / contracts

| Type | Parameters | Notes |
|---|---|---|
| `core.webhookTrigger@1` | `method` (POST), `path`, `responseMode` (immediately), `responseData` (firstItem), `dedupHeader`, `rateLimitPerMinute` | Credential slot `auth`: `httpHeader`, `httpBasic` or `webhookHmac`. Started by the API, never executed. |
| `core.respondToWebhook@1` | `respondWith` (`firstItem` \| `allItems` \| `json` \| `text` \| `noData`), `body`, `statusCode` (200), `headers` | Answers once per execution via `sdk.Respond`; passes items through. Sets `Content-Type` unless a header sets it. |

- Trigger item: `method`, `path`, `headers` (lower-case names, multiple values joined with `, `; the authentication header and `Cookie` removed), `query` (last value per name), and `body` (JSON for `application/json` and `+json`, an object for forms, otherwise text) or, for binary bodies (clearly binary media types, or not valid UTF-8), no body but binary data `data` (media type, file name from `Content-Disposition`); without a blob store (`COCON_BLOB_DIR`) such bodies stay inline as `bodyBase64`. Respond to Webhook passes items on with their binary data.
- `webhookHmac` fields: `secret`; `format` `plain` (default) or `stripe`. Plain: `header` (default `X-Hub-Signature-256`), `algorithm` `sha256`/`sha1`, `encoding` `hex`/`base64`, `prefix` (e.g. `sha256=`). Stripe: `Stripe-Signature: t=…,v1=…` over `"<t>.<body>"`, `tolerance` seconds (default 300).
- `Authenticate` returns `ErrUnauthorized` for a wrong request and another error when the credential cannot be used; both answer 401.

## Gotchas

- Comparisons are constant-time (`subtle`, `hmac.Equal`).
- A JSON body that does not parse is kept as text rather than rejected.
