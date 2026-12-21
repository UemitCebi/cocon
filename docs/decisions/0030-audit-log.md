---
title: 0030 Audit log
status: current
summary: 'Every request made with an agent token (REST or MCP) and every changing request made by a person is recorded in an append-only, tenant-scoped audit_events table. The row is written before the action runs (fail closed: no row, no action) and completed with the outcome afterwards. MCP tool calls are one event each, with their changing API calls as children. Rows hold who, which token and capabilities, the action, targets, outcome and a hash of the request body, never its content. Admins read the log per project or tenant; retention defaults to 365 days.'
---

# 0030. Audit log

- **Status:** accepted
- **Date:** 2026-12-13

## Context

[ADR 0029](0029-agent-tokens-and-mcp.md) lets agents act through agent
tokens. SPEC §10.2 and slice 3 require that every agent action be audited:
who acted, with which capability, and what changed or ran. Changes made by
people need the same trail. ADR 0026 also asks for traces of agent work
as raw material for crystallization.

## Decision

**What is recorded**
- Every authenticated request made with an **agent token**, reads
  included.
- Every **changing request** (not GET or HEAD) made by a person.
- Every **MCP tool call**, as one event. Changing API calls made by the
  tool become its child events (`parent_id`). The tool's internal reads
  (for example polling a run) are not recorded separately.
- Not recorded: reads by people, unauthenticated requests (login,
  webhooks, resume URLs). Those requests have their own logs and limits.

**What a row holds** (`audit_events`):
- **Who:** tenant, user, token ID and kind, and the token's capabilities.
- **Context:** the project once authorization has resolved it; `via`
  (`api` or `mcp`).
- **What:** the action (the route pattern, for example
  `POST /v1/projects/{id}/deploy`, or `mcp run_jobs_a`), the targets (path
  parameters, and the created resource from `Location`), and the request
  body's SHA-256 and size.
- **Outcome:** the HTTP status or tool result, the error code and message,
  start and finish times.
- **Never content:** request bodies can hold personal data from fixtures
  and real inputs. The hash proves which content was sent without storing
  it. Capturing content for crystallization traces is a later, opt-in
  decision.

**Fail closed and write-ahead.**
- The row is inserted *before* the handler runs. If that fails, the request
  is refused with 503, so nothing happens unaudited.
- After the handler, the row gets its outcome. A row without an outcome
  means the process stopped mid-request.
- This is simpler than writing the row in the same transaction as each
  change, and it covers actions that span several transactions (deploys,
  test runs).

**Append-only.**
- `cocon_app` may insert and select, and may update only the outcome
  columns of rows that have no outcome yet. A trigger refuses any other
  change.
- Rows are deleted only by retention, through a definer function.

**Reading.**
- `GET /v1/projects/{id}/audit` needs `project:manage`.
- `GET /v1/audit` covers the whole tenant and needs `user:manage`.
- Both filter by time, user, token and `via`, newest first, with a cursor.
- Agent tokens cannot read the log.

**Retention.** `tenants.audit_retention_days`, default 365, null keeps
forever. Set through `PATCH /v1/tenant` like the other retention fields,
and pruned by the existing retention loop.

## Consequences

- An agent's every step can be reviewed afterwards, and an action that
  could not be audited does not happen.
- Each audited request costs two small writes.
- Without bodies the log says *that* a draft changed, not *how*. The
  workflow's versions and drafts hold the content; the body hash links
  the two.

## Alternatives considered

- **Same transaction as each change:** exact, but every handler would
  need to pass the audit row into its store call, and multi-transaction
  actions would still need a separate record. Rejected for v1.
- **Log lines only:** they can be lost, cannot be queried per project, and
  are not append-only. Rejected.
- **Recording reads by people:** high volume with little value for agent
  governance. Rejected for now.
- **Storing request bodies:** the most useful for traces, but it puts real
  data into a long-lived log. Deferred to an opt-in.

## Implementation notes

- The MCP server rebuilds its tool list on every request, because it is stateless. The workflow listing behind the list is marked `audit.WithCoveredReads` and is not recorded: building tools is not an action. Reads made inside a tool call are covered the same way.
- Completing an event that is already finished is an error (`ErrNotFound`). The caller logs it; it never overwrites.
- The guard trigger lets only `cocon_queue` delete. Rows still cascade with their tenant, so a future tenant deletion must run as `cocon_queue`.
- Routes whose bodies carry passwords or credential data (`PUT /v1/me/password`, `POST /v1/users`, `PATCH /v1/users/{id}`, credential create and update) record no body hash. An unsalted SHA-256 of a guessable secret would let readers of the log find it offline. Other bodies are hashed, so a low-entropy input could be confirmed by someone who guesses it; a keyed hash would close that and is left for later.
- Tests: `TestAuditLog` in `internal/store` and in `internal/api`.
