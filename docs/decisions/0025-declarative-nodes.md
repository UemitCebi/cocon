---
title: 0025 Declarative node format
status: current
summary: Nodes that wrap one HTTP API can be written as JSON definitions instead of Go. A definition names a base URL, credential types with a fixed auth scheme, and operations. Each operation has its parameters, a request template using the existing {{ }} expressions (with params, json and response in scope), a response mapping to items, error and retry conditions, and optional cursor pagination. v1 definitions are built into the binary; Slack is the first.
---

# 0025. Declarative node format

- **Status:** accepted
- **Date:** 2026-12-13

## Context

Slice 2c ([SPEC §4.3](../SPEC.md#43-slice-2--production-use)) adds
integration nodes. Most of them are thin wrappers around a JSON-over-HTTP
API. Writing each one in Go repeats the same work: request building, auth,
status classification, pagination and response mapping. n8n solves this
with declarative nodes. We want the same: a node as data, run by one
generic implementation. A later step can then let tenants upload their own
definitions, without running their code.

## Decision

**Where definitions live**
- v1 definitions are JSON files embedded in the binary
  (`internal/nodes/declarative/defs`). They are loaded and checked at
  startup, and a broken built-in definition stops the process (like a
  duplicate node type).
- Tenant-uploaded definitions come later. The format carries `"format": 1`
  so that it can evolve, and it already follows their constraints: no
  code, and no hosts other than the base URL.

**Templates use the existing expressions**
- Request parts and response mappings are `{{ }}` expressions
  ([ADR 0007](0007-expression-language.md)). There is no second template
  language. They are compiled once at load time with extra top-level names:
  - `params`: the operation's parameters, already evaluated by the engine
    for the item;
  - `json`: the item;
  - `response`: `{statusCode, headers, body}`, for response mappings only.
- Workflow expressions do not see these names. The expression package
  gets an opt-in `Options.Extra`, and its conformance corpus is unchanged.
- User values flow into templates as data. They are never parsed as
  templates, so a parameter cannot inject an expression.
- **Credentials are not in scope.** Each credential type of a definition
  declares a fixed auth scheme (`bearer`, `header`, `query` or `basic`) and
  the fields it reads. The generic node applies it, so templates can never
  copy a secret into a URL, body or error message.

**What an operation is (v1 scope)**
- One HTTP request per page. The URL is the definition's `baseUrl` plus the
  operation's `path`.
  - Dynamic path segments are escaped as a whole, so they cannot add
    segments.
  - `query` and `body` (`json` or `form`) are templates. Keys whose value
    is null are dropped, so optional parameters need no conditionals.
- Response mapping:
  - `items` is an expression giving an array (one item per element;
    non-objects become `{value}`) or an object (one item). The default is
    the response body.
  - `errorIf` and `errorMessage` turn API-level failures into errors, for
    APIs that answer HTTP 200 with `ok: false`, like Slack. `retryIf` marks
    such errors as retryable.
  - HTTP status codes are classified like the HTTP node: 408, 429 and 5xx
    are retryable, other 4xx are permanent.
- Cursor pagination: `next` is an expression for the next cursor, and the
  cursor is sent in the query parameter `param`. Pagination stops when the
  cursor is empty, after `maxPages` pages (default 10, at most 100), or at
  50,000 items.
- Multi-step operations (upload then attach, polling) stay in Go nodes.

**Node shape**
- One node type per definition, with an `operation` parameter. Its
  parameter schema is generated from the union of the operations'
  parameters. A parameter name used by two operations must have the same
  schema.
- Required parameters per operation are checked when the workflow is saved
  (`sdk.ParamValidator`) and again at run time. The schema subset has no
  `if`/`then`.
- Mode `perItem`. The node is idempotent only if every operation is marked
  `idempotent`.
- HTTP goes through the [netguard](../architecture/modules/netguard.md)
  client like the HTTP node. Responses are limited to 16 MiB, and only
  JSON or text responses are supported.

**Slack as proof**
- Node type `slack.api@1`, with credential type `slackApi` (a bot `token`,
  sent as a bearer token).
- Operations: `postMessage`, `updateMessage`, `listChannels` (paginated)
  and `getUser`.
- OAuth2 installation comes later, with the UI (authorization-code flow).

## Consequences

- A new JSON API integration is one definition file plus a test against
  `httptest`, with no new Go code.
- Response mappings see numbers in the expression domain
  (`expression.Normalize`). Integers beyond int64 become strings there.
  Bodies passed through without an `items` expression keep exact numbers.
- Per-operation idempotency is coarse: one non-idempotent operation makes
  the whole node non-idempotent.
- Uploaded definitions will need a schema version policy, and probably a
  host allow-list per tenant. Both are deferred.

## Alternatives considered

- **A separate template syntax** (for example Go templates): two languages
  to learn and two to secure. Rejected.
- **Exposing credentials to templates:** flexible, but secrets could end up
  in URLs or logs. Rejected in favour of fixed auth schemes.
- **One node type per operation:** a cleaner idempotency flag, but it
  clutters the node palette, and n8n users expect one node per service
  with an operation choice.
