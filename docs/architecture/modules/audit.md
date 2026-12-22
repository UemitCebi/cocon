---
title: audit module
status: current
summary: The audit log (ADR 0030) — event types and the request context that connects the API's write-ahead recording, auth's project resolution and the MCP server's tool-call events; the recording middleware lives in api, storage in store.
related_code:
  - internal/audit
  - internal/api/audit.go
  - internal/mcpserver/audit.go
---

# audit

## Responsibility

Records what agents and people do
([ADR 0030](../../decisions/0030-audit-log.md)):
- every request made with an agent token;
- every changing request made by a person;
- every MCP tool call.

The `internal/audit` package holds only types and context helpers. Three
other packages do the work:
- [api](api.md) records requests;
- [mcpserver](mcpserver.md) records tool calls;
- [store](store.md) writes and reads `audit_events`.

## Key files

- `internal/audit/audit.go`:
  - `ViaEngine` marks events that cocon records on its own, without user and token; so far `ActionRegressed` (`workflow.regressed`, [ADR 0045](../../decisions/0045-crystallization.md)), written by [store](store.md).
  - `Begin` and `End` are the two writes of an event.
  - `Recorder` is the store interface: `BeginEvent` and `EndEvent`.
  - `Event` is the running request's event. `SetProject` sets its project; auth calls it once `Authorize` resolves the project.
  - `WithParent` and `Parent` link API calls to the MCP tool call they serve.
  - `WithCoveredReads` and `CoveredReads` mark reads that are not recorded on their own.
- `internal/api/audit.go`:
  - `auditable` decides which requests are recorded. `audited` wraps the handler: it writes ahead, hashes the body, captures the status and up to 4 KiB of an error answer, then completes the event.
  - The list handlers serve `GET /v1/projects/{id}/audit` and `GET /v1/audit`.
- `internal/mcpserver/audit.go`: `addTool` registers a tool so that each call becomes one event. Its targets are string arguments named `…Id` or `key`, and it stores the hash of the arguments.
- Tests:
  - `internal/store/audit_test.go` (`TestAuditLog`): write-ahead and complete, append-only, RLS, retention.
  - `internal/api/audit_integration_test.go` (`TestAuditLog`): what is recorded, MCP children, paging and filters, read permissions, fail closed.

## Interfaces / contracts

- **Recorded:**
  - Authenticated requests by agent tokens, reads included.
  - Requests by people other than GET and HEAD.
  - MCP tool calls, as `mcp <tool>` with `via` = `mcp`.
  - API calls made inside a tool: the changing ones are recorded as children (`parentId`, `via` = `mcp`). Their reads are covered by the tool's event.
  - The reads the MCP server makes for itself to build the tool list are not actions and are not recorded.
  - The replay of an approved agent request is a child of the approve event, with `via` = `approval` ([ADR 0031](../../decisions/0031-approval-policies.md)). `audit.WithParentVia` sets the parent; `audit.EventFrom` returns the running event.
- **Not recorded:** reads by people, and unauthenticated routes (login, webhooks, resume URLs).
- **Write-ahead, fail closed:**
  - `BeginEvent` runs before the handler. If it fails, the API answers 503 `audit_unavailable` and an MCP tool answers with a tool error; the action does not run.
  - `EndEvent` runs after the handler, without the request's cancellation.
  - A row without `finishedAt` means the process stopped mid-request.
- **Event fields:**
  - `action` is the route pattern, for example `POST /v1/workflows/{id}/executions`.
  - `targets` holds the path parameters plus `location` for created resources.
  - The project is the token's project for agent tokens. For people it is the first project `Authorize` resolved.
- **Content:** never stored. Only `requestSha256` (hex) and `requestBytes` of what the handler read are kept. Routes in `secretBodies` (passwords, credential data) keep neither, because an unsalted hash of a guessable secret can be reversed by guessing.
- **Reading:**
  - Project log: `project:manage`. Tenant log: `user:manage`. Agent tokens cannot read either.
  - Newest first. `limit` is 1–200 (default 50). `cursor` takes `nextCursor`.
  - Filters: `via`, `userId`, `tokenId`, `since` and `until` (RFC 3339).

## Gotchas

- Each audited request costs two writes in their own transactions. These are separate from the action's transaction, so an action can commit and still lose its `EndEvent`, for example in a crash. The row then stays unfinished, which shows that the action began.
- A handler that changes something on a GET would go unrecorded for people. Keep changes off GET.
- A new tool in mcpserver must use `addTool`, not `mcp.AddTool`, or its calls go unrecorded.
- `audit_events` rows cascade with their tenant, but the guard trigger lets only `cocon_queue` delete. A future tenant deletion must go through a definer function owned by `cocon_queue`.
