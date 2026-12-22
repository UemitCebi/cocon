---
title: Start here — agent builders
status: current
summary: Entry path for people who connect AI agents to cocon — issue a scoped agent token, connect any MCP client, let agents author, run or act through cocon, gate actions behind approval and read the audit log.
related_code:
  - internal/mcpserver
  - internal/api/approvals.go
  - internal/audit
---

# Start here: agent builders

You want AI agents to do real work in your systems (sync data, call APIs,
send mail) without handing them API keys and hoping. With cocon the agent
gets a token that allows a few things in one project; cocon holds the
credentials, asks a person where you want one, and records every call.

## 1. See it (one command)

[`examples/agent-demo`](../../examples/agent-demo/README.md): a scripted
agent builds, tests and deploys a workflow over MCP, cannot run it until a
person approves, and never sees the API key it uses (checked in every
answer and the audit log). A second script, `crystallize.sh`, shows an
agent's repeated steps become a workflow that a person approves on evidence.

## 2. Connect your agent

```sh
cocon agent-token create --capability author   # prints the MCP config for your client
```

Copy-paste configurations for Claude Code, Cursor, VS Code, Windsurf,
Codex and any Streamable HTTP client are in
[connecting an agent](agents-mcp.md#2-connect-the-agent).

## 3. Choose what the agent may do

| Capability | The agent can | Typical agent |
|---|---|---|
| `invoke` | run published workflows (each a tool `run_<key>`, optionally only some) and read their executions | an assistant that uses workflows as tools |
| `diagnose` | read workflows, executions and node outputs; record fixtures | an agent that investigates failures |
| `author` | everything `diagnose` can, plus export, validate, deploy drafts and run test fixtures | a coding agent in your workflow repository |
| `act` | run single nodes (`call_node`) with credentials by name, limited to the node types and credentials on the token | an agent that does work in other systems |

Details and the tools each capability lists:
[what the agent sees](agents-mcp.md#3-what-the-agent-sees),
[ADR 0029](../decisions/0029-agent-tokens-and-mcp.md).

## 4. Keep a person in the loop

- **Approvals:** a policy turns an agent's publish, run, deploy or action
  into a request a person approves in `/ui/`; what was approved is pinned
  ([require approval](agents-mcp.md#4-require-approval-for-some-actions),
  [ADR 0031](../decisions/0031-approval-policies.md)).
- **Audit:** every agent call is recorded before it runs, refused ones
  included ([review what the agent did](agents-mcp.md#5-review-what-the-agent-did),
  [ADR 0030](../decisions/0030-audit-log.md)).

## 5. From agent work to workflows

Agents that `act` group their calls into traces per task. Repeated
successful traces are the evidence from which `propose_workflow` builds a
workflow draft with fixtures, which a person reviews and publishes, so
routine work stops costing tokens
([guide](agents-mcp.md#from-repeated-work-to-a-workflow),
[ADR 0045](../decisions/0045-crystallization.md)).
