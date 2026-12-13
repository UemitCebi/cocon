---
title: nodes/httpnode module
status: current
summary: HTTP Request node (http.request@1) and the HTTP auth credential types httpBasic, httpBearer, httpHeader, httpQuery.
related_code:
  - internal/nodes/httpnode
---

# nodes/httpnode

## Responsibility

The `http.request@1` node ([engine design §8](../../ENGINE.md)) and its
credential types. The node gets its HTTP client injected (`New(client)`);
production passes the [netguard](netguard.md) client.

## Key files

Package `cocon.xebi.io/internal/nodes/httpnode`.

- `httpnode.go` — `Request` node, `CredentialTypes`, request building, auth, response decoding.
- `httpnode_test.go` — against an `httptest` server.

## Interfaces / contracts

- Description mode `perItem`. Parameters (all evaluated per item, numbers arrive as `json.Number`): `method` (GET), `url` (absolute http/https), `query` and `headers` (objects; arrays repeat), `bodyType` (`none`/`json`/`form`/`text`/`binary`; default `json` when a body is set on non-GET; `binary` sends the item's binary data named `binaryField` with its media type), `body`, `contentType` (text, binary), `responseFormat` (`auto`/`json`/`text`/`file`; `file`, and `auto` for clearly binary media types or non-UTF-8 bodies, store the body as binary data `binaryField` with media type and file name from `Content-Disposition` or the URL, and the item then has `statusCode` and `headers` only), `binaryField` (`data`), `timeout` (30s, max 5m), `neverError`, `idempotencyKey`.
- One output item per input item: `{statusCode, headers (lower-case, joined), body}`. JSON bodies keep exact numbers; non-UTF-8 bodies are rejected for now (binary comes later).
- Status ≥ 400 fails the item unless `neverError`: 408, 429 and 5xx are retryable, other 4xx permanent; the error includes up to 512 bytes of the body. Transport errors are retryable, blocked destinations permanent.
- Credential slot `auth` (optional): `httpBasic` (`user`, `password`), `httpBearer` (`token`), `httpHeader` (`name`, `value`), `httpQuery` (`name`, `value`). Auth is applied after user headers, so it wins.
- `idempotencyKey: true` sends `Idempotency-Key: <execution>:<node>:<scope>/<item>`.
- Not idempotent (crash → interrupted, not resent). Responses above 16 MiB fail.

## Gotchas

- Requests run sequentially per item; a `concurrency` option comes later.
- Transport errors strip the query string from URLs in messages (query auth, personal data).
