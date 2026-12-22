---
title: nodes/declarative module
status: current
summary: Embedded JSON definitions for Slack, Microsoft Graph, Google Workspace, Stripe, Notion, Linear and GitHub share one guarded HTTP implementation.
related_code:
  - internal/nodes/declarative
  - internal/nodes/internal/linkheader
---

# nodes/declarative

## Responsibility

Runs nodes that are defined as data ([ADR 0025](../../decisions/0025-declarative-nodes.md)).
A definition describes one JSON-over-HTTP API. The generic `Node` loads it,
generates its parameter schema, applies auth and runs the requests. The
definitions in `defs/` are built into the binary. `slack.json` is the
first.

## Key files

Package `cocon.xebi.io/internal/nodes/declarative`.

- `definition.go`: the format (`Definition`, `CredentialType`, `Auth`, `Operation`, `Request`, `Response`, `Pagination`) and `Load`, which parses strictly (unknown fields are errors), checks the definition and compiles the templates.
- `node.go`: `Node` (`New(def, client)`, `WithBaseURL` for tests), `Describe`, `ValidateParams`, `Execute`, request building, response mapping and pagination.
- `builtin.go`: `Builtin(client)` returns the nodes and credential types of the embedded definitions and panics on a broken one. `BuiltinDefinitions()` loads them.
- `defs/slack.json`: `slack.api@1`.
- `declarative_test.go`: the Slack operations against `httptest` (body, auth, pagination, per-item params, error mapping), the generic features (escaping, form bodies, optional credential, headers), rejected definitions, and registry and save-time validation.

## Interfaces / contracts

- **Definition:**
  - `format` must be 1. `type` and `version` give the node type (`slack.api@1`), alongside `displayName`, `description` and `category` (default `action`).
  - `baseUrl` must be https, with no query or user info.
  - `credentialTypes` are offered in the node's `auth` slot. `credentialRequired` makes the slot required.
  - `operations` maps a name to an operation.
- **Delegated OAuth2** ([ADR 0054](../../decisions/0054-declarative-oauth-pagination.md)) uses `"credentialTypes":[{"type":"oauth2AuthorizationCode"}]`. Set `credentialRequired` for operations that need a grant. The vault supplies the token. Each page checks the resource origin and blocks redirects and token echoes.
- **Inline credential types:** each has `type`, `displayName` and `fields` (`sdk.CredentialField`), plus `auth`. The auth scheme is one of:
  - `bearer` (`field`);
  - `header` (`name`, `field`);
  - `query` (`name`, `field`);
  - `basic` (`userField`, `passwordField`).

  The node applies auth after the template headers. Templates cannot read credentials.
- **Operation:**
  - `displayName`, `description`, and `idempotent`.
  - `params`: a JSON Schema per parameter, in the schema subset of the [schema](schema.md) module.
  - `required`.
  - `request`:
    - `method`: GET, POST, PUT, PATCH or DELETE.
    - `path`: starts with `/`, no query.
    - `query`, `headers`, and `body` with `bodyType` `json` (default) or `form`.
  - `response`: `items`, `errorIf`, `errorMessage`, `retryIf`.
  - `pagination`: one of `next` with `param`, `next` with `graphqlVariable`, `linkHeader` or `nextUrl`, plus `maxPages` (default 10, at most 100).
- **Template scope:** `params` holds the operation's parameters, evaluated per item and normalized; parameters that are not set are absent. Templates also see `json` (the item), `item.index` and `execution.id`. Response fields add `response` (`{statusCode, headers, body}`).
- **Request building:**
  - Each path segment is compiled on its own. A dynamic segment is escaped as a whole (`url.PathEscape`), so `../admin` stays one segment. An empty dynamic segment is an error.
  - Keys of `query` and `body` objects whose value is null are dropped recursively.
  - Query and form values are rendered as text; arrays repeat the key.
  - Requests send `Accept: application/json`, with a 30 s timeout per request.
- **Parameters:**
  - The node's parameter schema is `operation` (an enum) plus the union of all operations' parameters, with `additionalProperties: false`.
  - `ValidateParams` runs when the workflow is saved. For a literal operation, it checks that the operation exists, that its required parameters are set (not empty), and that no other operation's parameters are given.
  - Required parameters are checked again at run time.
- **Response:**
  - HTTP status ≥ 400 fails: 408, 429 and 5xx are retryable, other codes permanent. The message includes up to 512 bytes of the body unless the definition sets `omitErrorBody` to true for status-only errors.
  - JSON bodies are decoded with exact numbers. Other UTF-8 bodies become text; binary bodies are refused. The limit is 16 MiB.
  - Then `errorIf`: if true, the node fails with `<displayName>: <errorMessage>`, which is retryable if `retryIf` is true.
  - Items come from `items`, or else the body:
    - an array gives one item per element;
    - an object gives one item;
    - null gives none;
    - any other value becomes `{value}`.
  - Lineage points to the input item (perItem).
- **Empty responses:** an empty body maps to null. To emit a receipt, use `"items":"{{ {accepted: response.statusCode == 202} }}"` in the response mapping.
- **URL pagination:** set `"nextUrl":"{{ response.body['@odata.nextLink'] }}"`. A missing, null or empty link ends the scan. The next absolute URL replaces the path and query. Redirects, origin changes, user information, fragments, repeated URLs and further links at the page limit fail the item. The 50,000 item cap applies.
- **Cursor pagination:** after each page, `next` is evaluated. A non-empty cursor is sent as the query parameter `param` in the next request. Paging stops at `maxPages` or fails at more than 50,000 items. Set `pagination.failOnLimit` to true to reject repeated request URLs and fail when another cursor remains at the cap.
- **Node description:** mode `perItem`. The node is idempotent only if every operation is.
- **`slack.api@1`:**
  - Credential `slackApi` (`token`, a bot token sent as bearer), required.
  - `postMessage` (`channel`*, `text`, `blocks`, `threadTs`, `unfurlLinks`) → `{channel, ts, message}`.
  - `updateMessage` (`channel`*, `ts`*, `text`, `blocks`).
  - `listChannels` (`types`, `excludeArchived`) → one item per channel, 200 per page, up to 50 pages.
  - `getUser` (`user`*) → the user.
  - `ok: false` fails with Slack's error code. `ratelimited`, `internal_error`, `fatal_error`, `service_unavailable` and `request_timeout` are retryable.

## Gotchas

- Response expressions see numbers normalized (`expression.Normalize`), so integers beyond int64 become strings there. Without an `items` expression, the body keeps exact numbers.
- Production passes the [netguard](netguard.md) client. A definition's base URL on a private network needs `COCON_HTTP_ALLOWED_CIDRS`, like the HTTP node.
- Adding a definition means adding a file to `defs/` and a test. Changing a released definition's behaviour needs a new `version`, as for Go nodes.

## Microsoft Graph

The embedded Graph definitions use the global v1.0 endpoint and require
a delegated [Entra credential](../../guides/oauth2.md) in slot `auth`.
See [example workflows](../../../examples/microsoft/README.md).

- `microsoft.teams@1` offers `postMessage` with `teamId`, `channelId` and
  plain `text`. It returns `id` and `webUrl`. A post may be duplicated
  by a retry. The node is non-idempotent.
- `microsoft.outlook@1` uses the connected mailbox. `listMessages` reads
  metadata from `folderId` with optional inclusive UTC `since`, ascending
  by receipt time, up to 100 pages. `getMessage` requests a text body by
  `messageId`. Both reads request immutable IDs. `sendMail` sends plain
  `text` and `subject` to one `to` address, returning an acceptance flag.
  The mixed node is non-idempotent.
- `microsoft.excel@1` addresses a workbook by `itemId` in the signed-in
  user's OneDrive. `listTables` and `readRows` follow up to 100 pages.
  Row operations use `tableId` (name or ID). `readRows` accepts `skip`
  and `top`. `appendRows` submits a two-dimensional `values` array per
  input and maps the returned row index and values. The node is non-idempotent.

## Google Workspace

These nodes require a separate [delegated credential](../../guides/oauth2.md#google-workspace)
per resource origin in `auth`. See the [examples](../../../examples/google/README.md).

- `google.sheets@1` accepts `spreadsheetId` and an A1 `range`. `readRows`
  emits one `{values: [...]}` per row using unformatted values. An empty
  range emits nothing. `appendRows` inserts a matrix of `values` as RAW
  and emits the API's updates object. The mixed node is non-idempotent.
- `google.drive@1` offers `listFiles` with optional Drive `query` and
  `getMetadata` with `fileId`. Both request id, name, mimeType,
  modifiedTime, size and parents. The list follows page tokens through
  empty pages and fails on incomplete searches, cycles or a continuation
  after page 100. Both operations are idempotent.
- `google.gmail@1` uses `gmail.readonly` for the connected mailbox.
  `listMessages` accepts optional `query` and `labelIds` and returns
  message and thread IDs, rejecting repeated page tokens and searches
  above 100 pages. `getMessage` takes `messageId` and returns metadata
  with selected headers. `includeBody` requests the full MIME payload.
  Both operations are idempotent.

## Service tokens

[Service examples](../../../examples/services/README.md) use the required
`auth` slot with a provider-specific token credential. HTTP errors omit
provider bodies.

- `stripe.api@1` uses `stripeApi`. `listPaymentIntents` takes optional
  `createdSince` (Unix seconds, inclusive) and `customerId`. It pages
  using the last ID while `has_more` is true and fails beyond 100 pages.
  `getPaymentIntent` takes `paymentIntentId`. Both reads return only
  id, amount, currency, status and created. Client secrets and metadata
  are excluded.
- `notion.api@1` uses `notionApi` and API version `2026-12-01`.
  `getPage` takes `pageId` and returns id, url, lastEditedTime and inTrash.
  `listBlocks` takes a page or block ID in `blockId` and reads immediate
  children (up to 100 pages). It emits id, type, hasChildren and the
  concatenated plain text of rich text spans. Both operations are
  idempotent and exclude file objects.
- `linear.api@1` uses `linearApi` with a personal key in Authorization.
  `getIssue` accepts `issueId`. `listIssues` requests 50 records per page
  in updated order. Both queries are idempotent and reject partial data
  when GraphQL returns errors, including HTTP 200 responses.

- `github.api@1` uses `githubApi` with a fine-grained token. `listIssues`
  accepts owner, repo, optional state and since, following up to 100 pages.
  `getIssue` takes owner, repo and number. Both reads mark pull requests
  with `isPullRequest`.

### Link headers

For GET requests set `pagination.linkHeader` to true instead of supplying
a cursor or next URL expression. The shared Link parser finds `rel="next"`.
The same absolute URL, origin, redirect, cycle and page limits apply as
for `nextUrl`.

### GraphQL pagination

Set `pagination.graphqlVariable` to an unused variable name, such as
`after`, and `next` to the response cursor expression. This mode requires
an idempotent JSON POST with a `variables` object and cannot be combined
with query or URL pagination. The first request uses the template.
Subsequent requests add the cursor to a fresh copy of the variables,
keeping the query unchanged. Repeated cursors and continuations beyond
`maxPages` fail. See [Linear](../../../internal/nodes/declarative/defs/linear.json).
