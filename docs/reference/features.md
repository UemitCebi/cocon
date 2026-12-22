---
title: Features
status: current
summary: What works today, area by area — engine, nodes, workflows as code, agents and governance, deployment and client tooling — with links to the guide for each.
---

# Features

What works today in cocon, area by area. ✅ is built, tested and
documented; 🗺️ is on the roadmap. Where the work stands overall is in
the [launch progress log](../launch/progress.md).

| Area | State |
|---|---|
| Workflow definition format: strict parsing, canonical encoding, content-addressed versions | ✅ |
| Graph compiler: topological order, fan-in, loop bodies and scopes, validation | ✅ |
| Pure planner: decides what to enqueue, what to skip and when an execution finishes | ✅ |
| Postgres queue on `node_runs`: `SKIP LOCKED` claim, lease fencing, `LISTEN/NOTIFY` | ✅ |
| Workers with timeout, heartbeat, retry and `onError` handling, plus a crash sweeper | ✅ |
| Tenant-scoped transactions with RLS, migrations | ✅ |
| Expressions ([expr-lang/expr](https://github.com/expr-lang/expr)) in node parameters | ✅ |
| Core nodes: Manual Trigger, No-Op, Set, If, Filter, Switch, Merge, Split Out, Aggregate, Loop, Stop and Error, Wait | ✅ |
| Public node SDK (`pkg/sdk`) with test doubles | ✅ |
| Code node (QuickJS), HTTP Request and Postgres nodes, encrypted credentials | ✅ |
| CLI: `cocon run workflow.json` runs a workflow file and prints the result | ✅ |
| Auth: users, login, personal API tokens, projects, roles (`/v1/auth`, `/v1/me`, `/v1/users`, `/v1/projects`) | ✅ |
| HTTP API for workflows (drafts, publish, rollback, versions), executions and credentials | ✅ |
| Retry an execution from a node (`POST /v1/executions/{id}/retry`) | ✅ |
| Observability: Prometheus metrics, OpenTelemetry traces, structured logs | ✅ |
| Chaos tests (real processes killed mid-run), golden workflow tests, an API end-to-end test, benchmarks | ✅ |
| Inferred output schemas per node and port (`GET /v1/workflows/{id}/schemas`) | ✅ |
| Webhook and schedule triggers, durable waits and approvals, resume API | ✅ |
| Error workflows, sub-workflows, retention, binary data with a blob store | ✅ |
| OneDrive and SharePoint document libraries (list, metadata, download, upload) | ✅ |
| Service connectors (Stripe PaymentIntent reads, Notion pages and blocks, Linear and GitHub issues) | ✅ |
| Utility nodes (date & time, CSV/JSON/XML files, crypto, compression) and declarative nodes (Slack, Microsoft Teams channel messages, Outlook mail, Excel tables, Google Sheets, Drive metadata and Gmail reads) | ✅ |
| Workflows as code: `cocon validate`, `plan`, `deploy`, `pull` for a repository of workflow files ([guide](../guides/workflows-as-code.md)) | ✅ |
| Test fixtures: pinned nodes, assertions, safe by default, `cocon test` ([guide](../guides/workflows-as-code.md#testing)) | ✅ |
| Agent tokens (invoke, diagnose, author) and an MCP server for agents ([guide](../guides/agents-mcp.md)) | ✅ |
| Audit log of agent actions and changes (`/v1/projects/{id}/audit`, `/v1/audit`) | ✅ |
| Approval policies for agent publishes, runs and deploys (`/v1/projects/{id}/approval-policies`, `/v1/approvals`) | ✅ |
| Review UI at `/ui/` on main — approval evidence and diffs, workflow graphs and versions, execution recovery, agent access, credentials, members and audit | ✅ |
| Workflow state, pagination, deduplication; SMTP, IMAP, S3, SFTP, LLM nodes; OAuth2 client credentials and [authorization code](../guides/oauth2.md) | ✅ |
| Agents act through cocon (`call_node`) with traces and approval policies | ✅ |
| Repeated agent work becomes a workflow draft with fixtures (`propose_workflow`), published on evidence and flagged when it fails ([guide](../guides/agents-mcp.md#from-repeated-work-to-a-workflow)) | ✅ |
| Production deployment: signed multi-arch image, Compose with TLS and backups, Helm chart, systemd; master key rotation; Grafana dashboard and alerts ([deployment](../guides/deployment.md), [operations](../guides/operations.md)) | ✅ |
| Client tooling: signed release binaries, Homebrew, `install.sh`, `cocon login`/`init`/`agent-token`, GitHub Action ([install](../guides/install-cli.md)) | ✅ |
| Full UI, plugins | 🗺️ [roadmap](../SPEC.md#14-roadmap) |
