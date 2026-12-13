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
curl -X POST "$COCON_URL/v1/projects/$PROJECT/agent-tokens" \
  -H "Authorization: Bearer $COCON_TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "claude-code on my laptop", "capabilities": ["author"], "expiresAt": "2027-01-31T00:00:00Z"}'
```

The answer contains the token (`cca_…`) once. Store it like a password.

| Capability | The agent can | Typical use |
|---|---|---|
| `invoke` | run published workflows (optionally only those in `workflows`) and read their executions | an agent that uses workflows as tools |
| `diagnose` | read workflows, executions and node outputs; record fixtures | an agent that investigates failures |
| `author` | everything `diagnose` can, plus export, validate, deploy drafts and run test fixtures | a coding agent that builds workflows |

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

## 4. Review what the agent did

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
- Recorded fixtures (`record_fixture`) contain real execution data. The agent should replace personal data and secrets before storing them.
