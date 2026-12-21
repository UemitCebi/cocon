---
title: Repository metadata (draft)
status: draft
summary: Proposed GitHub description, topics and homepage for the repository, ready for the maintainer to apply; nothing here is applied automatically.
---

# Repository metadata (draft)

Repository settings are the maintainer's decision
([launch-readiness §7](../reference/launch-readiness.md#7-decisions-taken-2026-12-20)).
This page holds the proposal, ready to paste.

## Description (≤ 350 characters; GitHub shows about the first 120 in search)

Recommended:

> Self-hosted workflow automation server for engineers and their AI agents. Durable, multi-tenant, Go + Postgres. Agents build and run workflows over MCP with scoped tokens, approvals and an audit log, and never see your credentials.

Shorter alternative:

> Agents decide, cocon executes: a self-hosted, durable workflow server where AI agents build and run automations over MCP without ever holding credentials.

## Topics (GitHub allows 20)

`workflow-automation`, `workflow-engine`, `automation`, `self-hosted`,
`mcp`, `mcp-server`, `ai-agents`, `agents`, `durable-execution`,
`postgres`, `golang`, `go`, `multi-tenant`, `n8n-alternative`,
`integration`, `etl`, `data-sync`, `workflows-as-code`, `devops`,
`llm`

`n8n-alternative` is a common search term on GitHub; keep it only while the
comparison table in the README backs it up.

## Homepage

Until a domain is chosen: the docs site, <https://uemitcebi.github.io/cocon/>,
once GitHub Pages is on and the first deploy has run
([docs site](../meta/maintenance.md#the-docs-site)). Before that, leave it
empty rather than pointing at the repository itself.

```sh
gh repo edit UemitCebi/cocon --homepage https://uemitcebi.github.io/cocon/
```

## Apply

```sh
gh repo edit UemitCebi/cocon \
  --description "Self-hosted workflow automation server for engineers and their AI agents. Durable, multi-tenant, Go + Postgres. Agents build and run workflows over MCP with scoped tokens, approvals and an audit log, and never see your credentials." \
  --add-topic workflow-automation,workflow-engine,automation,self-hosted,mcp,mcp-server,ai-agents,agents,durable-execution,postgres,golang,go,multi-tenant,n8n-alternative,integration,etl,data-sync,workflows-as-code,devops,llm
```

Also worth turning on in the settings: Discussions (for questions that are
not bugs) and private vulnerability reporting (pairs with `SECURITY.md` in
milestone 2).
