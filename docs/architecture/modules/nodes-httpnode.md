---
title: nodes/httpnode module
status: current
summary: HTTP Request node (http.request@1) with pagination (Link header, next URL, cursor, page, offset; one item per record) and the HTTP auth credential types httpBasic, httpBearer, httpHeader, httpQuery and oauth2ClientCredentials (token fetched, cached and renewed by the node; ADR 0034).
related_code:
  - internal/nodes/httpnode
  - internal/nodes/internal/linkheader
---

# nodes/httpnode

## Responsibility

The `http.request@1` node ([engine design §8](../../ENGINE.md)) and its
credential types. The node gets its HTTP client injected (`New(client)`);
production passes the [netguard](netguard.md) client.

## Key files

Package `cocon.xebi.io/internal/nodes/httpnode`.

- `httpnode.go` — `Request` node, `CredentialTypes`, request building, auth, response decoding.
- `pagination.go` — the `pagination` parameter ([ADR 0032](../../decisions/0032-sync-primitives.md)): `paginate`, `recordsOf`, `lookup` (dotted paths; a key containing dots matches whole first), `linkNext` (RFC 8288).
- `pagination_test.go` — every mode against one `httptest` server, credentials on every page, limits and refusals.
- `httpnode_test.go` — against an `httptest` server.

## Interfaces / contracts

- Description mode `perItem`. Parameters (all evaluated per item, numbers arrive as `json.Number`): `method` (GET), `url` (absolute http/https), `query` and `headers` (objects; arrays repeat), `bodyType` (`none`/`json`/`form`/`text`/`binary`; default `json` when a body is set on non-GET; `binary` sends the item's binary data named `binaryField` with its media type), `body`, `contentType` (text, binary), `responseFormat` (`auto`/`json`/`text`/`file`; `file`, and `auto` for clearly binary media types or non-UTF-8 bodies, store the body as binary data `binaryField` with media type and file name from `Content-Disposition` or the URL, and the item then has `statusCode` and `headers` only), `binaryField` (`data`), `timeout` (30s, max 5m), `neverError`, `idempotencyKey`.
- **Pagination** (`pagination.mode`: `linkHeader`, `nextUrl` + `nextPath`, `cursor` + `cursorPath` + `param`, `page` / `offset` + `param`, optional `start`, `pageSize`): the node follows the pages and emits one item per record from `itemsPath` (empty: the body is the array; non-objects become `{"value": …}`), lineage to the input item. Paging stops without a next link/URL/cursor, on an empty page, on a short page (`pageSize`), or a repeated cursor. More than `maxPages` (100, at most 1000) fails permanently unless `onMaxPages: stop`; more than 50,000 records fail. Next URLs must keep the first request's scheme and host (credentials go with every page); relative links resolve against the current page. Needs JSON responses; not with `bodyType: binary`, `responseFormat: file|text` or `idempotencyKey`. An error on a page fails the whole item (retry re-fetches all pages).
- Without pagination, one output item per input item: `{statusCode, headers (lower-case, joined), body}`. JSON bodies keep exact numbers; non-UTF-8 bodies are rejected for now (binary comes later).
- Status ≥ 400 fails the item unless `neverError`: 408, 429 and 5xx are retryable, other 4xx permanent; the error includes up to 512 bytes of the body. Transport errors are retryable, blocked destinations permanent.
- Credential slot `auth` (optional): `httpBasic` (`user`, `password`), `httpBearer` (`token`), `httpHeader` (`name`, `value`), `httpQuery` (`name`, `value`), `oauth2ClientCredentials` (`tokenUrl`, `clientId`, `clientSecret`, optional `scope`, `audience`, `clientAuth` basic|body; [ADR 0034](../../decisions/0034-oauth2-client-credentials.md)). Auth is applied after user headers, so it wins, and on every page of a paginated request.
- OAuth2 (`oauth2.go`): the token is fetched through the node's client (network policy applies; https except loopback), cached per process by credential ID and a hash of its fields, renewed 30 s before expiry (5 min without `expires_in`), one fetch shared by concurrent runs (singleflight). A 401 from the API drops the token and makes the error retryable. Token endpoint 4xx are permanent (OAuth2 `error` and a truncated description), 408/429/5xx and transport errors retryable. `TestOAuth2ClientCredentials`.
- `idempotencyKey: true` sends `Idempotency-Key: <execution>:<node>:<scope>/<item>`.
- Not idempotent (crash → interrupted, not resent). Responses above 16 MiB fail.

## Gotchas

- Requests run sequentially per item; a `concurrency` option comes later.
- Transport errors strip the query string from URLs in messages (query auth, personal data).

## Delegated access

`oauth2AuthorizationCode` uses a vault-managed access token. The request
must match the configured resource origin. Redirects and responses that
echo a raw token are refused. No automatic replay is attempted. See the
[connection guide](../../guides/oauth2.md).

## Shared delegated requests

The HTTP and declarative nodes share `internal/credential/resource.go`
for resource origin checks, redirect prevention and detection of reflected
access tokens before response mapping ([ADR 0054](../../decisions/0054-declarative-oauth-pagination.md)).

HTTP Request and declarative nodes share `internal/nodes/internal/linkheader`
to extract the next URL from a Link header. Each caller checks the
destination against its original origin before sending credentials.
