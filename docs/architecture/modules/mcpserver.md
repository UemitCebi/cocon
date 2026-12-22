---
title: mcpserver module
status: current
summary: The MCP server for agents (ADR 0029) — a stateless Streamable HTTP endpoint at /mcp on the API server, built on the official Go SDK, that accepts agent tokens only and offers tools by capability (read, author, run_<key> per published workflow); tools call the REST API in-process with the agent's token.
related_code:
  - internal/mcpserver
---

# mcpserver

## Responsibility

Lets agents (Claude Code, Cursor, orchestrators) use cocon through MCP
([ADR 0029](../../decisions/0029-agent-tokens-and-mcp.md), SPEC §10.2). The
package holds no business logic and no permission checks of its own.
Every tool calls the [api](api.md) routes in-process with the agent's
token, so the agent token rules of [auth](auth.md) apply exactly as they
do over HTTP.

## Key files

Package `cocon.xebi.io/internal/mcpserver`.

- `server.go`:
  - `New(Config)` returns the `/mcp` handler. It authenticates the bearer token, refuses everything but agent tokens (401, or 403 with a hint), limits bodies to 16 MiB, and serves `mcp.NewStreamableHTTPHandler` in stateless JSON mode.
  - The per-request server factory builds the tool list from the token's capabilities.
  - `instructions` is the server's guide for agents; `projectNote` adds the token's project ID, so agents can write `cocon.json`.
- `tools.go`: tool inputs (schemas are inferred from the structs; `omitempty` marks optional fields), the read, author and run tools, `ToolName`, and the result helpers. `await` polls an execution and collects the outputs of chosen nodes; the run tools and `call_node` share it.
- `act.go`: the tools of the `act` capability ([ADR 0045](../../decisions/0045-crystallization.md)): `call_node`, `end_trace`, `get_trace`. The `call_node` description lists the token's `actTypes` and `actCredentials`. `taskHint` points from a task to its published workflow, unless that is flagged as regressed; then `tools.fallback` in the description and answers of `run_<key>` and `run_workflow` points back to `call_node`.
- `audit.go`: `addTool` registers every tool so that each call is one audit event (`mcp <tool>`, [ADR 0030](../../decisions/0030-audit-log.md)). The tool's in-process API calls carry the event as their parent, so the changing ones are recorded as children. If the event cannot be written, the tool answers with an error and does not run.
- `schemas.go`, `schemas/definition.json`, `schemas/fixture.json`: the input schemas of definitions (`validate_workflow`, `deploy`, `run_tests`) and fixtures (`run_tests`). `inputSchema` puts them into the inferred tool schema at dot paths such as `workflows[].definition`. The schemas describe the formats and accept extra fields; the server still validates strictly. `TestSchemas` checks them against the golden workflows, the guide's examples and the workflows and fixtures in `examples/`.
- `guide.md`: the authoring guide returned by `get_authoring_guide`. `TestMCP` runs its example workflows and fixtures (VAT, and the incremental GitHub sync with state and pagination) as written, so the guide cannot drift from what cocon accepts. The sync example leaves `since` out on the first run (`{{ state.since }}` is `null`, and null query values are dropped): defaulting to the Unix epoch, as the guide first did, makes GitHub return nothing. After the slice 4 milestone the guide also says to keep arrays and objects as values (Postgres writes them as JSON) and to run one fixture with the fetch node live before deploying, since pinned fixtures hid that bug. The guide lists the credential types HTTP Request accepts, including `oauth2ClientCredentials` (ADR 0034), and has an "LLM node" section (structured answers, retry, pinning; ADR 0035) a "Sending email" section (ADR 0036) an "S3" section (ADR 0037), an "SFTP" section (ADR 0039) and a "Reading email" section with the IMAP polling pattern and the difference between `date` and `receivedAt` (ADR 0041); the incremental-sync section points to `core.dedupe@1` for sources without a watermark (ADR 0040). The fixtures section and the fixture schema describe `$binary` for pinning and asserting files (ADR 0042); the reading-email section shows Split Out with `binaryFromField` for one item per attachment (ADR 0043); the Code node section describes `item.binary` and `readBinary` (ADR 0044); the expressions section lists `nodes["<id>"]` (ADR 0045 step 0); "Acting through cocon (call_node)" explains tasks, traces, `end_trace` and act approvals (ADR 0045 step 1).
- `inproc.go`: `apiCall` (an in-process request to the API with the agent's token) and `apiError`.
- The tests are in the api package (`internal/api/mcp_integration_test.go`, `TestMCP`), because they need the full server. They use the SDK's own client.

## Interfaces / contracts

- **Endpoint:** `POST /mcp`, Streamable HTTP, stateless: no sessions and no SSE. GET answers 405. Any API replica can serve any request. Mounted by `api.NewHandler`.
- **Tools by capability:**
  - **All tokens:** `get_execution`, `get_node_output`, `get_approval`.
  - **`diagnose` or `author`:** `get_authoring_guide`, `list_approval_policies`, `list_workflows`, `get_workflow`, `list_executions`, `get_workflow_state`, `describe_node_types` (a summary, or full descriptions for the named types), `record_fixture`.
  - **`author`:** `export_workflows`, `validate_workflow` (a dry-run deploy of one workflow; the plan with issues is the answer), `deploy` (drafts by key, optional `dryRun`; it has no publish parameter), `propose_workflow` (a draft from the traces of a task, `POST /v1/projects/{id}/proposals`; [crystallize](crystallize.md)), `request_publish` (needs a publish approval policy; optional `fixtures` as evidence), `run_tests`.
  - **`invoke`:** `run_workflow` (by key or ID, resolved at call time) and one `run_<key>` tool per published workflow the token may invoke. `/` becomes `_` (keys contain no `_`, so names stay unique); workflows without a key get `run_<id>`.
  - **`act`:** `call_node` (one node by type with params, credentials by name, input items, a `task` and an optional `traceId`; `POST /v1/projects/{id}/actions`, then it waits like `run_<key>` and returns the outputs of node `action` with the `traceId`, and a `hint` with the `run_<key>` tool when a published workflow does the task), `end_trace` (`succeeded` or `failed`, with a note), `get_trace`, and `describe_node_types`, `get_authoring_guide` and `list_approval_policies` for tokens without `diagnose` or `author`.
- **`run_<key>`:**
  - It starts the published version and polls until the execution stops running, for at most `RunWait` (60 s).
  - It returns the status, the error, and the outputs of the version's last nodes: nodes without outgoing connections, top-level runs only, at most 100 items per port (`truncated`).
  - A run still running or waiting durably returns its execution ID and a hint to use `get_execution`.
- **Approvals ([ADR 0031](../../decisions/0031-approval-policies.md)):** a gated call returns the API's `{approval, message}` as its result, not an error, and the run tools return it instead of waiting. The instructions and the guide tell agents to inform their user and to follow the approval with `get_approval`.
- **Errors:** an API error becomes a tool error (`isError`) with the API's message and code. Validation failures of `deploy` and `run_tests` include the plan with its issues. IDs are parsed as UUIDs before they reach a path; node IDs and scopes are escaped.

## Gotchas

- `tools/list` runs again on every request, because the server is stateless. The run tools need one workflow listing per request.
- A new API capability reaches agents only when a tool here maps it.
- Tool names change when a workflow's key changes; agents list tools again. Clients such as Claude Code keep the tool list from connect time, so a workflow published later has no `run_<key>` tool until they reconnect; `run_workflow` covers that gap.
- When the definition or fixture format changes, update `schemas/` and `guide.md` with it.
- In-process calls skip the access log; the `/mcp` request itself is logged.
- Register tools with `addTool`, never `mcp.AddTool` directly, or their calls go unaudited ([audit](audit.md)).
- Building the tool list reads the workflows with `audit.WithCoveredReads`. Those reads are not agent actions and are not recorded, so an MCP request alone adds no audit event.
