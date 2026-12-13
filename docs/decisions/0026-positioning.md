---
title: 0026 Positioning — agents decide, cocon executes
status: current
summary: cocon is reliable, secure automation for engineers, with AI agents as the main authors and callers of workflows. Engineers' glue work (sync, ingestion, connecting proprietary systems) is the main workload. Governance for agent-driven automation (scoped capabilities, approvals, audit, credential isolation) and crystallization (turning repeated agent work into reviewed deterministic workflows) are the differentiators. Non-technical canvas users and in-workflow agent frameworks are out of scope for now. The roadmap is re-cut accordingly.
---

# 0026. Positioning: agents decide, cocon executes

- **Status:** accepted
- **Date:** 2026-12-13

## Context

cocon started as "n8n, but with fair licensing, a modern foundation and
AI operations" (SPEC §1, Draft v0.3). After slice 2b we asked again whether
that is the right target. Three observations came up.

1. **n8n already owns its niche.** It lets any person build processes and
   put LLMs into them. Hitting the same niche a second time, solo, is not
   a reason to exist.
2. **Authoring has moved to agents.** People describe automation and
   agents write it, with Claude Code, Cursor or a multi-agent orchestrator.
   The canvas becomes a place to review and observe, not to build.
3. **Engineers automate "stupid" processes.** They use n8n-like tools for
   data syncs, ingestion pipelines and connecting proprietary systems to
   their own, to avoid daily manual work without running a cron server.
   What they need is reliability, security, auth and clear scope.

We checked the landscape in December 2026 before deciding.

- **n8n**'s built-in MCP server builds, validates and test-runs
  workflows. It was execute-only until April 2026; building came with
  n8n 2.13+. MCP Server Trigger and Client nodes exist, and n8n
  recommends coding agents as MCP clients. *"Agents build workflows over
  MCP" is now table stakes, not a differentiator.*
- **Windmill** is code-first: scripts in 20+ languages, flows,
  workflow-as-code since April 2026, a CLI and two-way git sync (free for
  up to 2 users), and `wmill init` writes AGENTS.md and skills for coding
  agents. *It is the closest competitor for engineers' glue work, and a
  mature one.*
- **Kestra** has declarative YAML flows, 1,700+ plugins, and an AI copilot
  that writes the same YAML as engineers, so it goes through their
  existing approval processes. *"Agents write declarative definitions,
  humans approve" is already part of its pitch.*
- **Temporal** frames agents as the control plane that starts durable
  workflows: agents judge, workflows execute exact steps. An Agent Harness
  in early preview adds a policy layer with approval pauses around tool
  calls, and Nexus hands off between agents and long processes. *This
  validates our thesis, but Temporal is code-first and has no connectors,
  tenants or credential model.*
- **Arcade** (authorization-first) and **Composio** (integration-first)
  keep tokens away from the model and scope agent credentials per tool or
  toolkit. Arcade grants the intersection of the user's and the agent's
  permissions. Audit logging of tool calls is reported as a gap. Composio
  reported a credential-exposure incident in May 2026, which shows that
  holding credentials is a liability that self-hosting avoids.
- **Crystallization** is an active research topic. Examples are Progressive
  Crystallization from Microsoft (agent-found IT-ops fixes promoted, on
  evidence, to deterministic zero-token workflows after human review, and
  demoted on regression), TraceCompiler and SKILL-DISCO. *We found no
  workflow product that owns it.*

## Decision

**Thesis.** cocon is reliable, secure automation for engineers. AI agents
are its main authors and callers: *agents decide, cocon executes.*
Workflows are the deterministic, credential-safe, auditable layer between
agents (or schedules) and real systems.

**Primary user.** Engineers and platform teams. They set up cocon, define
what agents may do, and review and approve drafts. Agents write drafts and
invoke workflows through scoped capabilities. Non-technical users building
on a canvas are out of scope for now.

**Workload and differentiators.** These were weighed separately, because
the research changed the picture.

- **Main workload: engineers' glue work.** That means data syncs,
  ingestion, and connecting proprietary systems with your own. It is what
  cocon runs day to day, so it must be excellent. But Windmill, Kestra and
  n8n are strong here, so it is *not* our differentiator.
- **Differentiator 1: governance for agent-driven automation.**
  - Capability-scoped tokens: an agent may run workflow X with input
    matching its schema, or may only create drafts in project P.
  - Approval policies per action class.
  - An audit log of every agent action.
  - Agents never hold credentials.
  - Network scope (netguard) and tenant isolation (RLS).

  Arcade and Composio do parts of this for single tool calls. Nobody
  combines it with durable, versioned workflows, self-hosted.
- **Differentiator 2: crystallization.** An agent's repeated work becomes a
  reviewed, deterministic workflow draft. It is promoted on evidence (runs,
  tests) and flagged when it regresses. Research shows the pattern works,
  and no product owns it yet.
- **Foundation, kept:** one Go binary plus Postgres, self-hosted, fair
  licensing (AGPL engine, Apache SDK), durable execution, draft/publish
  with content-addressed versions.

**What follows for the product.**
- **Workflows as code come first:** files in the engineer's repo, a CLI to
  validate, plan and deploy, and CI checks. The API, MCP and later a UI are
  views on the same definitions.
- **The MCP server moves from slice 5 to the next slice**, and it is built
  around scopes from the start: invoke-only capabilities, draft-only
  authoring, an execution and diagnosis view, and an audit trail.
- **Test fixtures and dry runs.** An agent must be able to show that its
  draft works before a person approves it.
- **Incremental sync primitives for glue work:** durable workflow state
  (watermarks and cursors), polling triggers, deduplication.
- **The UI shrinks to review and observability:** diffs, executions,
  approvals, credentials. A full canvas editor becomes optional and later.
- **The LLM node stays** (BYOK, [ADR 0012](0012-llm-byok.md)) for steps
  that need judgment. An in-workflow agent framework (LangGraph or
  AgentKit style) is not a goal: agents live outside and call in.
- **Integration breadth comes from declarative nodes**
  ([ADR 0025](0025-declarative-nodes.md)). Agents can write them safely,
  and an OpenAPI-to-definition generator is planned.

**What we are not.** Not a visual builder for non-technical users. Not an
agent framework. Not a catalog of a thousand hosted connectors. Not a
credential custodian for third-party agents in the cloud.

## Consequences

- SPEC §1 (vision, goals, non-goals), §3 (principles), §10 (AI) and §14
  (roadmap) are rewritten. The rest of 2c (connectors, OAuth2 client
  credentials, LLM node) moves into the new slices. Utility nodes and
  declarative nodes are done.
- Some earlier choices now carry more weight: draft/publish, version
  hashing, enforced schemas, the credential vault, netguard, and data-only
  declarative nodes. Nothing built so far conflicts with the new direction.
- The roadmap now tests the thesis early. Pointing a coding agent at cocon
  through MCP, with scoped tokens, is the next milestone. If agents cannot
  author and operate workflows well through it, the thesis is wrong, and
  we will know before building a UI.
- **Risks:**
  - n8n or Windmill may add scoped agent governance. Our defence is doing
    it thoroughly and self-hosted, not being first.
  - Crystallization is research-grade, so it is slated after the basics.
  - The project stays solo and experimental. The thesis is meant to keep
    scope coherent, not to win a market.

## Alternatives considered

- **Stay an n8n alternative for everyone** (low floor, canvas first):
  the niche is taken and needs a large UI investment. Rejected.
- **A pure engineer tool** ("Temporal with tenants, credentials and
  approvals", no agent angle): coherent but narrower, and it ignores the
  shift in authoring. Its strengths are kept as the foundation.
- **An in-workflow agent framework** (agent nodes, memory, vector stores):
  crowded (n8n, LangGraph, AgentKit, Temporal integrations), and it puts the
  non-determinism inside the layer that should be deterministic. Rejected
  as a goal; the LLM node covers single judgment steps.

## Sources (checked 2026-12-13)

- n8n: [MCP server can now build workflows](https://blog.n8n.io/n8n-mcp-server/), [docs](https://docs.n8n.io/connect/connect-to-n8n-mcp-server)
- Windmill: [repository](https://github.com/windmill-labs/windmill), [git sync on Community Edition](https://www.windmill.dev/changelog/git-sync-community-edition), [changelog](https://www.windmill.dev/changelog)
- Kestra: [AI automation](https://kestra.io/ai-automation), [VentureBeat on declarative orchestration](https://venturebeat.com/data/taking-a-declarative-approach-to-data-orchestration-with-this-open-source)
- Temporal: [Who needs workflows when you have agents?](https://temporal.io/blog/who-needs-workflows-when-you-have-agents), [Agent Harness](https://temporal.io/blog/temporal-agent-harness-durable-agent-infrastructure)
- Arcade and Composio: [Arcade vs Composio](https://www.arcade.dev/compare/arcade-vs-composio/), [Composio on credential lifecycle](https://composio.dev/content/agent-credential-lifecycle), [Nango's comparison](https://nango.dev/blog/best-enterprise-grade-agent-api-integration-providers/) (a competitor of both)
- Crystallization: [Progressive Crystallization](https://arxiv.org/html/2607.07052v1), [TraceCompiler](https://arxiv.org/html/2608.02680)
