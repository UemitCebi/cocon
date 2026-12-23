---
title: Connecting an agent (MCP)
status: current
summary: How to give a coding agent scoped access to a cocon project — issue an agent token with the right capabilities (cocon agent-token create), copy-paste MCP configurations for Claude Code, Cursor, VS Code, Windsurf, Codex and generic Streamable HTTP clients, and what the agent can and cannot do.
---

# Connecting an agent (MCP)

Agents work with cocon through its MCP server at `/mcp`. They use an
**agent token**, which you issue for one project with exactly the
capabilities the agent needs. The design is in
[ADR 0029](../decisions/0029-agent-tokens-and-mcp.md).

To see the whole loop (an agent authors, tests and requests a publish, a
person approves, the run survives losing every worker) in 40 seconds on
your machine, run [examples/agent-demo](../../examples/agent-demo/README.md).

## 1. Issue an agent token

In the review UI (`/ui/`), select the project, open **Agent
tokens** and choose **Create token**. Limit invoke to named workflows and
act to specific node types and credential names. Save the one-time token
in your client’s environment before choosing **Done**. Open **Approval
policies** to review which actions can run without a person. Project
administrators can revoke a token or filter the **Audit log** by agent.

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
- An agent cannot publish on its own or manage people or tokens. With a publish policy, an author can request a human decision.
- Workflows and allowed `act` calls can use credentials. The vault does not return their secret values to the agent. Review [what that authority permits](../architecture/threat-model.md#identity-and-delegated-authority) before issuing a token.
- Project admins see and revoke every agent token of the project: `GET` and `DELETE /v1/projects/{id}/agent-tokens[/{tokenId}]`.

## 2. Connect the agent

Every client needs the same two things: the URL `https://<server>/mcp`
(Streamable HTTP, stateless) and the header `Authorization: Bearer cca_…`.
`cocon agent-token create` prints the snippets below with your URL filled
in. They read the token from the environment variable `COCON_AGENT_TOKEN`
wherever the client supports it, so the token never lands in a file you
commit:

```sh
export COCON_AGENT_TOKEN=cca_…   # in your shell profile or a secret manager, not in the repository
```

Restart or reload the client after changing its configuration. Clients
load the tool list once per connection (see [section 3](#3-what-the-agent-sees)).

### Claude Code

```sh
claude mcp add --transport http cocon https://cocon.example.com/mcp \
  --header "Authorization: Bearer $COCON_AGENT_TOKEN"
```

This stores the expanded token in `~/.claude.json` for the current
project (`--scope user` for all projects). To share the server with your
team, commit a `.mcp.json` instead; Claude Code expands `${VAR}` in URLs
and headers at start:

```json
{
  "mcpServers": {
    "cocon": {
      "type": "http",
      "url": "https://cocon.example.com/mcp",
      "headers": { "Authorization": "Bearer ${COCON_AGENT_TOKEN}" }
    }
  }
}
```

Check with `claude mcp list`, or `/mcp` in a session.

### Cursor

`~/.cursor/mcp.json` (all projects) or `.cursor/mcp.json` (this project):

```json
{
  "mcpServers": {
    "cocon": {
      "url": "https://cocon.example.com/mcp",
      "headers": { "Authorization": "Bearer ${env:COCON_AGENT_TOKEN}" }
    }
  }
}
```

### VS Code (GitHub Copilot agent mode)

`.vscode/mcp.json`, or the user configuration (*MCP: Open User
Configuration*). VS Code asks for the token once and stores it in its
secret storage:

```json
{
  "inputs": [
    { "type": "promptString", "id": "cocon-token", "description": "cocon agent token", "password": true }
  ],
  "servers": {
    "cocon": {
      "type": "http",
      "url": "https://cocon.example.com/mcp",
      "headers": { "Authorization": "Bearer ${input:cocon-token}" }
    }
  }
}
```

`"Bearer ${env:COCON_AGENT_TOKEN}"` works too. Newer VS Code versions
also read the portable Copilot format (`mcpServers` with
`"type": "http"` and `"Bearer ${COCON_AGENT_TOKEN}"`, in
`~/.copilot/mcp-config.json`), which has no `${input:…}`.

### Windsurf

`~/.codeium/windsurf/mcp_config.json`, then *Refresh* in the Cascade MCP
panel:

```json
{
  "mcpServers": {
    "cocon": {
      "serverUrl": "https://cocon.example.com/mcp",
      "headers": { "Authorization": "Bearer ${env:COCON_AGENT_TOKEN}" }
    }
  }
}
```

Recent builds accept `url` as well as `serverUrl`; some newer builds read
`~/.config/devin/mcp_config.json` instead.

### Codex (OpenAI Codex CLI)

```sh
codex mcp add cocon --url https://cocon.example.com/mcp --bearer-token-env-var COCON_AGENT_TOKEN
```

or in `~/.codex/config.toml`:

```toml
[mcp_servers.cocon]
url = "https://cocon.example.com/mcp"
bearer_token_env_var = "COCON_AGENT_TOKEN"   # the variable's name, not the token
```

Codex reads the variable when it starts; it does not expand `${…}` in
the file.

### Other clients

Any client with the Streamable HTTP transport: URL
`https://cocon.example.com/mcp`, header
`Authorization: Bearer cca_…`. cocon's endpoint is stateless (no
session ID, no server-sent events needed) and answers `401` without a
valid agent token.

Clients that only start local (stdio) servers, such as Claude Desktop's
configuration file, can bridge with
[mcp-remote](https://github.com/geelen/mcp-remote):

```json
{
  "mcpServers": {
    "cocon": {
      "command": "npx",
      "args": ["mcp-remote", "https://cocon.example.com/mcp", "--header", "Authorization:${AUTH_HEADER}"],
      "env": { "AUTH_HEADER": "Bearer cca_…" }
    }
  }
}
```

(No space after `Authorization:`: on Windows, spaces in arguments are not
passed through correctly; spaces in `env` values are fine.)

To check a token without a client:

```sh
curl -sS https://cocon.example.com/mcp -H "Authorization: Bearer $COCON_AGENT_TOKEN" \
  -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"curl","version":"1"}}}'
```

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
request, a query, a mail. It names credentials for the worker to resolve.
Each executed call has an execution you can inspect and an audit event. Issue the
token with the node types and credential names it may use; empty lists
allow nothing:

```sh
cocon agent-token create --project default --name "support agent" \
  --capability act --act-type http.request@1 --act-credential shop-api
```

The agent names each kind of work with a stable `task` (`refund-order`)
and groups the calls of one attempt into a trace, which it closes with
`end_trace` as succeeded or failed. Traces without a call for 24 hours are
closed as abandoned.

### From repeated work to a workflow

Once a task has succeeded at least three times with the same steps, an
`author` agent calls `propose_workflow` with the task
([ADR 0045](../decisions/0045-crystallization.md)). cocon compares the
traces and answers with a linear workflow draft, one fixture per trace and
a report. For three refunds the agent did step by step, the second step of
the draft reads:

```json
{"id": "step2", "type": "http.request@1", "credentials": {"auth": {"name": "shop-api"}},
 "params": {"method": "POST", "url": "https://shop.example.com/orders/{{ nodes[\"start\"].json.orderId }}/refund",
            "body": {"amount": "{{ json.body.total }}", "currency": "EUR"}}}
```

`EUR` was the same every time, the amount came out of step 1, and the order
number is the workflow's input. The report names values it could not
explain, traces with other steps (loops, branches) and calls that failed.

Nothing is saved: the agent fixes the draft, runs the fixtures and deploys
it, and a person publishes it, as with every workflow. The same works
without MCP:

```sh
curl -X POST "$COCON_URL/v1/projects/$PROJECT/proposals" \
  -H "Authorization: Bearer $COCON_TOKEN" -H 'Content-Type: application/json' \
  -d '{"task": "refund-order"}'
```

The answer holds the traces' real data. Replace personal data in the
fixtures before you store them.

To watch the whole cycle on a real server, run
[`examples/agent-demo/crystallize.sh`](../../examples/agent-demo/README.md#second-scenario-repeated-work-becomes-a-workflow).

**Publishing on evidence.** The draft names its origin in
`crystallizedFrom` (the task and the traces). With a
[publish policy](#4-require-approval-for-some-actions), the agent passes the
fixtures to `request_publish`. The approval then shows, in `/ui/` and in its
`summary.evidence`:
- the traces: outcome, note, and a link to every call;
- the fixtures: cocon ran them against the draft itself, and says for each
  whether its data is exactly what the trace recorded or was edited.

The approval stores results, not the fixtures' data. Failed fixtures do not
block; you decide.

Once published, the workflow owns the task. `call_node` with that task still
works, but its answer carries a hint to use `run_<key>` (if the token has
`invoke`), so the agent stops planning the steps again. A task belongs to
one workflow per project: the latest one published.

**When it stops working.** A failed run of the published version flags the
workflow as **regressed**. Set `settings.regressedAfter` in the definition
to wait for that many failures in a row (1 to 20). Test runs and cancelled
runs do not count. While it is flagged:
- the description and answers of `run_<key>` tell the agent to report the
  failure and to do the task with `call_node` again (with the `act`
  capability); those traces are the evidence for a fixed version;
- `/ui/` and `GET /v1/workflows/{id}` (`regression`) show the flag, and the
  audit log has a `workflow.regressed` event;
- the project's notification workflow was started once, if you set one:

```sh
curl -X PATCH "$COCON_URL/v1/projects/$PROJECT" \
  -H "Authorization: Bearer $COCON_TOKEN" -H 'Content-Type: application/json' \
  -d '{"notifyWorkflowId": "<workflow ID>"}'
```

It starts at its manual trigger with `regression` (`task`, `failures`),
`execution` (`id`, `error`, `lastNodeExecuted`, …) and `workflow` (`id`,
`name`, `key`), for example to post to Slack.

cocon never unpublishes the workflow. Publishing or rolling back to another
version clears the flag. If the workflow was not the cause, such as after
an outage, a person with `workflow:publish` clears it in `/ui/` or with
`DELETE /v1/workflows/{id}/regression`.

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
  - In the review UI at `/ui/`, open **Approvals**. Check the agent, scope, expiry and changed nodes. A passing fixture can use edited data. **Recorded** means its pinned outputs match the trace. Expand the JSON diff before approving a sensitive change. Approval runs the action immediately. Check the replay result, especially after a concurrent edit.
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
