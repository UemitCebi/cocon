---
title: Connecting an agent (MCP)
status: current
summary: How to give a coding agent (Claude Code, Cursor, any MCP client) scoped access to a cocon project — issue an agent token with the right capabilities, connect it to the /mcp endpoint, and what the agent can and cannot do.
---

# Connecting an agent (MCP)

Agents work with cocon through its MCP server at `/mcp`. They use an
**agent token**, which you issue for one project with exactly the
capabilities the agent needs. The design is in
[ADR 0029](../decisions/0029-agent-tokens-and-mcp.md).

## 1. Issue an agent token

```sh
cocon agent-token create --project default --capability author --expires 30d
```

It prints the token (`cca_…`) once, the MCP endpoint and ready-to-paste
configurations for Claude Code, Cursor, VS Code, Windsurf, Codex and
generic clients (`--client` picks one). Store the token like a password.
`cocon agent-token list` and `cocon agent-token revoke <id>` manage
tokens. The same works over the API: `POST /v1/projects/{id}/agent-tokens`
with `name`, `capabilities` and optional `workflows`, `actTypes`,
`actCredentials` and `expiresAt`.

| Capability | The agent can | Typical use |
|---|---|---|
| `invoke` | run published workflows (optionally only those in `workflows`) and read their executions | an agent that uses workflows as tools |
| `diagnose` | read workflows, executions and node outputs; record fixtures | an agent that investigates failures |
| `author` | everything `diagnose` can, plus export, validate, deploy drafts and run test fixtures | a coding agent that builds workflows |
| `act` | run single nodes with the project's credentials by name (`call_node`), limited to the node types in `actTypes` and the credentials in `actCredentials` | an agent that does work in other systems through cocon |

Rules that always apply:
- A token can never do more than you can do in the project, now or later. If your role is lowered, the token loses permissions too.
- Agents never publish, never use or see credentials, never run drafts, and never manage people or tokens. A person reviews and publishes what an agent wrote.
- Project admins see and revoke every agent token of the project: `GET` and `DELETE /v1/projects/{id}/agent-tokens[/{tokenId}]`.

## 2. Connect the agent

Claude Code:

```sh
claude mcp add --transport http cocon "$COCON_URL/mcp" --header "Authorization: Bearer cca_…"
```

Other clients: configure an MCP server with the Streamable HTTP transport,
the URL `<server>/mcp`, and the header `Authorization: Bearer cca_…`.

## 3. What the agent sees

The tools depend on the capabilities. An `author` agent typically works like this:
1. `get_authoring_guide` explains the workflow and fixture formats, expressions and the repository layout. The tool inputs also carry JSON Schemas.
2. `export_workflows` gives the drafts in source form.
3. It changes them and checks them with `validate_workflow`.
4. It writes fixtures and runs them with `run_tests`. Nodes that reach other systems must be pinned.
5. It saves the drafts with `deploy`.
6. You review the change and publish.

With `invoke`, each published workflow appears as a tool `run_<key>`, for
example `run_billing_sync-invoices`. The tool returns the result of the
run, or an execution ID for runs longer than a minute. Clients keep the
tool list they loaded when they connected, so a workflow published later
gets its `run_<key>` tool only after a reconnect (`/mcp` in Claude Code).
Until then the agent can use `run_workflow` with the key.

With `act`, the agent runs one node at a time with `call_node`: an HTTP
request, a query, a mail. It names credentials and never sees them, and
every call is an execution you can inspect and an audit event. Issue the
token with the node types and credential names it may use; empty lists
allow nothing:

```bash
curl -X POST http://localhost:8080/v1/projects/$PROJECT/agent-tokens \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "support agent", "capabilities": ["act"], "actTypes": ["http.request@1"], "actCredentials": ["shop-api"]}'
```

The agent names each kind of work with a stable `task` (`refund-order`)
and groups the calls of one attempt into a trace, which it closes with
`end_trace` as succeeded or failed. Traces without a call for 24 hours are
closed as abandoned. Succeeded traces of a task are the evidence from
which cocon will propose a workflow ([ADR 0045](../decisions/0045-crystallization.md)).

## 4. Require approval for some actions

Approval policies put a person in front of agent actions you choose
([ADR 0031](../decisions/0031-approval-policies.md)). They apply to agent
tokens only:

| Action | Without a policy | With a policy |
|---|---|---|
| `publish` | agents cannot publish | an `author` agent can request it (`request_publish`) |
| `run` | `invoke` agents run published workflows | runs of the covered workflows wait |
| `deploy` | `author` agents save drafts | changes to covered existing workflows wait (new workflows do not) |
| `act` | `act` agents run single nodes (`call_node`) | actions with the covered node types (`nodeTypes`, empty: all) wait |

```sh
curl -X PUT "$COCON_URL/v1/projects/$PROJECT/approval-policies/run" \
  -H "Authorization: Bearer $COCON_TOKEN" -H 'Content-Type: application/json' \
  -d '{"workflows": ["<workflow id>"], "expiresAfter": "4h", "notifyWorkflowId": "<optional workflow id>"}'
```

- **What the agent gets:** a gated request answers `202` with an approval, and the agent is told to wait.
- **Deciding:**
  - See what waits with `GET /v1/projects/$PROJECT/approvals?status=pending`. Each approval shows the stored request and a summary.
  - Decide in the review view at `/ui/` (it shows what would change as a diff), or with `POST /v1/approvals/{id}/approve` or `/reject`, optionally with `{"comment": "…"}`.
  - Deciding needs project admin; agents cannot decide.
- **What an approval runs:**
  - It runs the request at once, as the agent token is now.
  - If the draft, the published version or the deploy plan changed in the meantime, nothing happens and the approval shows `failed` with `approval_stale`.
- **Expiry:** requests expire after `expiresAfter` (default 24 h).
- **Notification:** `notifyWorkflowId` starts one of your published workflows with each request, for example to post it to Slack with links to approve.

## 5. Review what the agent did

Every tool call and every API request made with an agent token is recorded
in the audit log before it runs. Changes made by people are recorded too.
If the log cannot be written, the action is refused
([ADR 0030](../decisions/0030-audit-log.md)).

```sh
curl "$COCON_URL/v1/projects/$PROJECT/audit?tokenId=$TOKEN_ID" \
  -H "Authorization: Bearer $COCON_TOKEN"
```

- Each event shows:
  - the action (`mcp run_jobs_a`, or a route such as `POST /v1/projects/{id}/deploy`);
  - its targets and outcome;
  - the token and its capabilities.
- A tool's changing API calls appear as events with the tool call as `parentId`.
- Request content is not stored, only its SHA-256. Drafts and versions hold what changed.
- Reading the log needs project admin (`project:manage`). `GET /v1/audit` shows the whole tenant to user admins. Agents cannot read it.
- Events are kept for 365 days. Change this with `auditRetentionDays` in `PATCH /v1/tenant`.

## Gotchas

- Tokens with an invoke list and no other capability see only the listed workflows.
- Agents may mark fixture nodes `live` (run for real) only where they could run the workflow without a person: with `invoke` for it, and no run approval policy covering it.
- Recorded fixtures (`record_fixture`) contain real execution data. The agent should replace personal data and secrets before storing them.
