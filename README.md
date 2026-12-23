# cocon

[![ci](https://github.com/UemitCebi/cocon/actions/workflows/ci.yml/badge.svg)](https://github.com/UemitCebi/cocon/actions/workflows/ci.yml)
[![release](https://img.shields.io/github/v/release/UemitCebi/cocon)](https://github.com/UemitCebi/cocon/releases)
[![docs](https://img.shields.io/badge/docs-cocon.xebi.io-blue)](https://cocon.xebi.io/)
[![Go statement coverage baseline](docs/assets/go-coverage.svg)](docs/guides/testing.md#go-coverage)

**The self-hosted automation server your AI agents can't misuse.**
Engineers and their agents build durable workflows; cocon holds the
credentials, asks a person where you want one, and records every call.

[Deploy the server](#deploy-the-server) · [Review a request](#review-before-an-agent-acts) · [Connect an agent](#connect-your-team-and-agents)

[![An AI agent builds a workflow over MCP, a person approves it, every worker is killed mid-run and the run still finishes exactly once](docs/assets/agent-demo.gif)](examples/agent-demo/README.md)

<sub>The [agent demo](examples/agent-demo/README.md), recorded from
`examples/agent-demo/demo.sh` and checked in CI on every change.</sub>

## Review before an agent acts

Open `/ui/` to compare a draft with the published version, inspect the
traces and test results, then approve or reject. Select a node in a run
to see its outputs. These views require v0.4.0 or later.

| Review the evidence | Inspect a run |
| --- | --- |
| [![Approval with three recorded receipts and their test results](docs/assets/approval.png)](docs/assets/approval.png) | [![Execution graph and node runs in dark mode](docs/assets/execution.png)](docs/assets/execution.png) |

To try this UI from a checkout of main with Docker, run
`examples/agent-demo/crystallize.sh` and follow the approval link.

## Why cocon

- **Agents never see credentials.** Keys are encrypted per tenant and used
  by name inside node runs; no MCP answer or API response contains them.
  The demo searches every answer and the audit log for the key to prove it
  ([ADR 0018](docs/decisions/0018-credentials-and-outbound-http.md)).
- **Agent actions are scoped, approved and audited.** A token allows a few
  capabilities in one project, a policy makes publishing, running,
  deploying or acting wait for a person, and every call is logged before it
  runs, refused ones included ([agents and MCP](docs/guides/agents-mcp.md)).
- **Runs survive losing every worker.** Each node run is checkpointed in
  Postgres; when workers die, another one continues at the next node and
  finished steps do not run again. Chaos tests kill real processes in CI
  ([ADR 0005](docs/decisions/0005-durable-execution-checkpoints.md)).
- **Repeated agent work becomes a workflow.** After three similar runs of a
  task, cocon drafts a workflow from what the agent did; a person approves
  it with those runs and test results as evidence, and the next time is one
  call. If it starts failing, cocon flags it and the agent goes back to
  single steps
  ([how it works](docs/guides/agents-mcp.md#from-repeated-work-to-a-workflow)).

[![An AI agent refunds three orders step by step, cocon proposes a workflow, a person approves it with the evidence, the next refund is one call, and a failing workflow is flagged](docs/assets/crystallize-demo.gif)](examples/agent-demo/README.md#second-scenario-repeated-work-becomes-a-workflow)

<sub>Recorded from `examples/agent-demo/crystallize.sh`, checked in CI on
every change, too.</sub>

One Go binary plus Postgres. Multi-tenant, projects and roles,
workflows as code with test fixtures, and an MCP server, all in the
AGPL-3.0 edition: there is no paid tier.

## Deploy the server

Docker Compose v2 on a machine with a DNS name (or `localhost` to try it):

```sh
git clone --depth 1 https://github.com/UemitCebi/cocon.git && cd cocon/deploy/compose
./init.sh cocon.example.com          # writes .env with generated secrets
docker compose up -d --wait          # Caddy (automatic TLS), api, workers, scheduler, Postgres, backups
docker compose run --rm api admin bootstrap --tenant acme --email you@example.com
```

The image is signed and multi-arch; CI installs this bundle from scratch
on every change, restores a backup and rotates the master key. Kubernetes
(Helm), single VMs (systemd), hardening, upgrades and monitoring:
[operators' path](docs/guides/start-operators.md). Review the
[threat model](docs/architecture/threat-model.md) before granting agent access.

## Connect your team and agents

```sh
brew install uemitcebi/tap/cocon     # or: curl -fsSL https://raw.githubusercontent.com/UemitCebi/cocon/main/install.sh | sh
cocon login https://cocon.example.com
cocon init my-automations && cd my-automations
cocon test && cocon deploy           # fixtures run on the server; deploy saves drafts
cocon agent-token create --capability author   # prints MCP configs for Claude Code, Cursor, VS Code, Windsurf, Codex
```

Engineers keep workflows in git and deploy from CI with the
[GitHub Action](docs/guides/github-action.md)
([engineers' path](docs/guides/start-engineers.md)). Agents get only the
tools of their token ([agent builders' path](docs/guides/start-agent-builders.md)).

## How it compares

How each product handles agents and crashes in its free self-hosted
edition, from the vendors' own pages. Every cell links its source.

| | License | Agent access (MCP) | A person approves agent actions, on the server | Audit log, free self-hosted | A worker dies mid-run | Checked |
|---|---|---|---|---|---|---|
| **cocon** | [AGPL-3.0, SDK Apache-2.0](docs/decisions/0017-licensing.md) | [tokens scoped to capabilities, one project](docs/guides/agents-mcp.md#1-issue-an-agent-token) | [yes, approval policies](docs/decisions/0031-approval-policies.md) | [yes, every agent call](docs/decisions/0030-audit-log.md) | [resumes idempotent work, interrupts other in-flight nodes](docs/decisions/0005-durable-execution-checkpoints.md) | 2026-12-21 |
| **n8n** | [Sustainable Use License; `.ee.` files Enterprise](https://github.com/n8n-io/n8n/blob/master/LICENSE.md) | [per-workflow opt-in, OAuth or token](https://docs.n8n.io/advanced-ai/accessing-n8n-mcp-server/) | [only for n8n's own AI Agent tools](https://docs.n8n.io/advanced-ai/human-in-the-loop-tools/) | [no (log streaming is Enterprise)](https://docs.n8n.io/hosting/community-edition-features/) | [execution marked crashed](https://docs.n8n.io/deploy/host-n8n/keep-n8n-running/trace-executions-with-opentelemetry/span-reference) | 2026-12-21 |
| **Windmill** | [AGPL-3.0 core, enterprise code proprietary](https://github.com/windmill-labs/windmill/blob/main/LICENSE) | [token scopes or OAuth, chosen scripts and flows](https://www.windmill.dev/docs/core_concepts/mcp) | [no, left to the MCP client](https://www.windmill.dev/docs/core_concepts/mcp) | unclear: [docs say 14 days](https://www.windmill.dev/docs/core_concepts/audit_logs), [pricing says no](https://www.windmill.dev/pricing) | [restarted from the start, up to 3 times](https://www.windmill.dev/docs/core_concepts/environment_variables) | 2026-12-21 |
| **Kestra** | [Apache-2.0](https://github.com/kestra-io/kestra/blob/develop/LICENSE) | [basic auth only; tokens and OAuth are Enterprise](https://kestra.io/docs/ai-orchestration/mcp-server) | [no, left to the MCP client](https://kestra.io/docs/develop-with-ai/kestra-mcp-server) | [no (Enterprise)](https://kestra.io/pricing) | [resubmitted, runs at least once](https://kestra.io/docs/administrator-guide/server-lifecycle) | 2026-12-21 |
| **Temporal** | [MIT](https://github.com/temporalio/temporal/blob/main/LICENSE) | [pre-release server, read-only by default](https://github.com/temporalio/temporal-mcp) | [not documented](https://github.com/temporalio/temporal-mcp) | [no, and no RBAC](https://docs.temporal.io/self-hosted-guide/production-checklist) | [replayed; activities retried after timeout](https://docs.temporal.io/durable-execution) | 2026-12-21 |
| **Trigger.dev** | [Apache-2.0](https://github.com/triggerdotdev/trigger.dev/blob/main/LICENSE) | [OAuth scopes; off by default when self-hosted](https://trigger.dev/docs/mcp-remote) | [yes, write tools confirmed in the dashboard](https://trigger.dev/docs/mcp-remote) | [not documented](https://trigger.dev/docs/self-hosting/docker) | [retried from the top; no checkpoints self-hosted](https://trigger.dev/docs/self-hosting/docker) | 2026-12-21 |
| **Inngest** | [SSPL-1.0, Apache-2.0 after 3 years](https://github.com/inngest/inngest/blob/main/LICENSE.md) | [Cloud and dev server only](https://www.inngest.com/docs/ai-dev-tools/mcp) | [not documented](https://www.inngest.com/docs/ai-dev-tools/mcp) | [not documented](https://www.inngest.com/docs/self-hosting) | [completed steps kept, failed step retried](https://www.inngest.com/docs/learn/how-functions-are-executed) | 2026-12-21 |

The fuller benchmark (install stories, operator artifacts, agent-tool
layers) is in the [launch-readiness audit](docs/reference/launch-readiness.md#2-peer-benchmark).
Spotted something out of date? Please open an issue.

## Deployed benchmarks

Completed executions per second through the HTTPS API on an Apple M4 Pro,
with Postgres 18 and 16 slots per worker. Medians of three 300-execution
rounds per configuration, using 32 clients and built-in no-op nodes.

| Workflow | 1 worker | 2 workers |
|---|---:|---:|
| Single node | 569 | 589.2 |
| Ten in sequence | 60.2 | 85.1 |
| Eight in parallel | 112.9 | 78.6 |

Run `task bench:launch` and `task bench:resilience` to reproduce the
[2026-12-22 baseline](docs/reference/benchmarks.md#deployed-baseline),
including latency percentiles, worker loss, tenant isolation and raw results.
Fan-out varied widely between rounds.

## Status

**Pre-1.0 ([latest release](https://github.com/UemitCebi/cocon/releases)), a solo
project, and `cocon` is a working name.** Proven in CI: the engine and its
chaos tests, the MCP server, approvals and audit, and every install path
(Compose, Helm, systemd, `install.sh`, the GitHub Action).

On main, try [Microsoft 365](examples/microsoft/README.md),
[Google Workspace](examples/google/README.md) or
[Stripe, Notion, Linear and GitHub](examples/services/README.md).
The examples use pinned fixtures. Live Microsoft validation is pending.
See [delegated OAuth2 setup](docs/guides/oauth2.md) for connected runs.
Plugins are still planned. Formats may change between minor versions. Pin
versions and read the release notes. What works today:
[features](docs/reference/features.md); what comes next:
[roadmap](docs/reference/launch-readiness.md#5-roadmap).

## Documentation

The [docs site](https://cocon.xebi.io/) is built from
[`docs/`](docs/index.md): paths for operators, engineers and agent
builders, the [architecture](docs/architecture/overview.md), the
[engine design](docs/ENGINE.md) and the
[decision records](docs/decisions/README.md). Developing cocon itself:
[development guide](docs/guides/development.md). AI coding agents start
from [`AGENTS.md`](AGENTS.md) and [`docs/llms.txt`](docs/llms.txt).

## Contributing and license

Start with the [contributor guide](CONTRIBUTING.md) and
[Code of Conduct](CODE_OF_CONDUCT.md). For a JSON API, try the
[tested connector template](docs/guides/contribute-connector.md).
Open an issue before a larger change. Report vulnerabilities privately
through [SECURITY.md](SECURITY.md). See the [OpenSSF Scorecard reports](https://github.com/UemitCebi/cocon/actions/workflows/scorecard.yml)
for repository security checks.

cocon is [AGPL-3.0](LICENSE): self-host and modify it freely; if you offer
a modified version over a network, publish your changes. The node SDK in
[`pkg/sdk`](pkg/sdk) is [Apache-2.0](pkg/sdk/LICENSE), so nodes and plugins
can use any license ([why](docs/decisions/0017-licensing.md)).
