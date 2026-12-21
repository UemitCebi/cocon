# cocon

[![ci](https://github.com/UemitCebi/cocon/actions/workflows/ci.yml/badge.svg)](https://github.com/UemitCebi/cocon/actions/workflows/ci.yml)

**Reliable, secure automation for engineers and their AI agents. Agents decide, cocon executes.**

[![An AI agent builds a workflow over MCP, a person approves it, every worker is killed mid-run and the run still finishes exactly once](docs/assets/agent-demo.gif)](examples/agent-demo/README.md)

cocon runs the glue work engineers don't want to do by hand: syncing data
between systems, ingestion pipelines, connecting proprietary systems with
their own. Increasingly, AI agents write those workflows and call them.
cocon is the deterministic, credential-safe, auditable layer in between.
Agents draft, engineers approve, and agents invoke only what they are
scoped to ([why](docs/decisions/0026-positioning.md)).

Workflows are graphs of nodes, and data flows through them as lists of
items. cocon runs as one Go binary with Postgres
as its only stateful dependency. Every node run is checkpointed, so if a
worker dies partway through, another worker picks up from the last completed
node.

> **Status: pre-1.0.** `cocon` is a working name. This is a solo project.
> Slices 1 to 4 are complete: the durable engine, triggers, waits and
> approvals, workflows as code with test fixtures, agent tokens, an MCP
> server, an audit log, approval policies, a review view at `/ui/`, and
> connectors for HTTP (with pagination and OAuth2 client credentials),
> Postgres, SMTP, IMAP, S3, SFTP, Slack and LLMs (bring your own key). It
> deploys as a team server: a signed multi-arch image, Docker Compose with
> TLS and backups, a Helm chart, systemd units, each installed from scratch
> in CI ([deployment](docs/guides/deployment.md),
> [operations](docs/guides/operations.md)). Slice 5 has started: binary data
> in fixtures and the Code node, and agents acting through cocon with traces
> (the first step of crystallization). APIs and file formats may still
> change before 1.0; pin versions and read the release notes.

---

## Why

- **Durable by default.** Each completed node run and its outputs are
  committed in the same transaction that schedules the next nodes. Crashed
  work resumes from the last checkpoint instead of starting over.
- **Boring infrastructure.** One static binary plus Postgres. Postgres holds
  state, versions and the job queue. Other components (Valkey, NATS, object
  storage) get added only when a specific feature needs them.
- **Multi-tenant from day one.** All tenants share one schema, and Postgres
  row-level security isolates them inside the database.
- **Typed items.** Nodes exchange items made of JSON, binary refs and
  lineage that the engine tracks. Each port carries a JSON Schema, which
  enables field pickers and validation at design time.
- **Low floor, high ceiling.** Most nodes are configured through forms.
  Power users get expressions ([expr-lang/expr](https://github.com/expr-lang/expr)),
  a sandboxed JavaScript Code node and workflows-as-code.
- **Fair by design.** Collaboration features such as projects, groups, roles,
  versioning and publishing belong in the base product, not behind a paywall.

## What works today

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
| Utility nodes (date & time, CSV/JSON/XML files, crypto, compression) and declarative nodes (Slack) | ✅ |
| Workflows as code: `cocon validate`, `plan`, `deploy`, `pull` for a repository of workflow files ([guide](docs/guides/workflows-as-code.md)) | ✅ |
| Test fixtures: pinned nodes, assertions, safe by default, `cocon test` ([guide](docs/guides/workflows-as-code.md#testing)) | ✅ |
| Agent tokens (invoke, diagnose, author) and an MCP server for agents ([guide](docs/guides/agents-mcp.md)) | ✅ |
| Audit log of agent actions and changes (`/v1/projects/{id}/audit`, `/v1/audit`) | ✅ |
| Approval policies for agent publishes, runs and deploys (`/v1/projects/{id}/approval-policies`, `/v1/approvals`) | ✅ |
| Review view at `/ui/`: approvals with diffs, workflows, executions, audit | ✅ |
| Workflow state, pagination, deduplication; SMTP, IMAP, S3, SFTP, LLM nodes; OAuth2 client credentials | ✅ |
| Agents act through cocon (`call_node`) with traces and approval policies | ✅ |
| Production deployment: signed multi-arch image, Compose with TLS and backups, Helm chart, systemd; master key rotation; Grafana dashboard and alerts ([deployment](docs/guides/deployment.md), [operations](docs/guides/operations.md)) | ✅ |
| Client tooling: signed release binaries, Homebrew, `install.sh`, `cocon login`/`init`/`agent-token`, GitHub Action ([install](docs/guides/install-cli.md)) | ✅ |
| Full UI, plugins | 🗺️ [roadmap](#roadmap) |

## Quick start

### 1. Run a server

Docker Compose v2 on a machine with a DNS name, or `localhost` to try it.
The image is pulled, signed and multi-arch; nothing is built.

```sh
git clone --depth 1 https://github.com/UemitCebi/cocon.git && cd cocon/deploy/compose
./init.sh localhost                  # or cocon.example.com; writes .env with generated secrets
docker compose up -d --wait          # Caddy (TLS), api, workers, scheduler, Postgres, backups
docker compose run --rm api admin bootstrap --tenant acme --email you@example.com
```

Bootstrap asks for a password and prints the UI (`/ui/`), the MCP
endpoint (`/mcp`) and the next commands. Kubernetes (Helm chart) and
single VMs (systemd) are in the [operations guide](docs/guides/operations.md).
With `localhost`, Caddy signs with its own CA; let the CLI trust it with
`docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt . && export SSL_CERT_FILE=$PWD/root.crt`.

### 2. Install the CLI and deploy a workflow

```sh
brew install uemitcebi/tap/cocon     # or: curl -fsSL https://raw.githubusercontent.com/UemitCebi/cocon/main/install.sh | sh
cocon login https://localhost
cocon init my-automations && cd my-automations
cocon test && cocon deploy           # the fixture runs on the server; deploy saves a draft
```

Binaries for Linux, macOS and Windows (amd64, arm64) are checksummed and
signed ([installing the CLI](docs/guides/install-cli.md)). In CI, use the
[GitHub Action](docs/guides/github-action.md).

### 3. Connect an agent

```sh
cocon agent-token create --capability author   # prints MCP configs for Claude Code, Cursor, VS Code, Windsurf, Codex
```

The agent gets exactly the scoped tools of its token; publishing stays
with a person, and every call lands in the audit log
([agents and MCP](docs/guides/agents-mcp.md)).

### Developing cocon

You need Go 1.27, Docker and [Task](https://taskfile.dev). `task up`
starts Postgres, migrations and a locally built server on `:8080`;
`task test` runs everything, `task` lists the rest
([development guide](docs/guides/development.md)). Run a workflow file
directly against the dev database:

```bash
go run ./cmd/cocon run examples/vat.json -i '[{"net":100},{"net":50}]' -o text
```

[`examples/github-sync`](examples/github-sync/README.md) is the reference
incremental sync (GitHub issues → Postgres) with its fixture, as a
repository the CLI and the GitHub Action validate, test and deploy.

## Architecture

```
                 ┌───────────────────────────┐
  UI, CLI, Agent▶│ API  (REST/OpenAPI)       │
                 └─────────────┬─────────────┘
                               ▼
                 ┌───────────────────────────┐      ┌──────────────────────┐
                 │ Postgres                  │◀────▶│ Workers (N replicas) │
                 │ state · queue · RLS ·     │ jobs │ engine · nodes ·     │
                 │ versions                  │      │ sandbox              │
                 └───────────────────────────┘      └──────────────────────┘
```

A single binary runs every role, chosen at start:

```bash
cocon serve --role=api|worker|scheduler|all
cocon migrate up|down|status
cocon run workflow.json [-i input.json] [-o json|text]
cocon admin bootstrap --tenant <slug> --email <email> [--project <name>] [--password-stdin]
cocon version
```

How a manual run flows: an execution and its trigger node run are inserted.
A worker claims the node run and executes the node. A commit transaction
stores the outputs, and the pure planner enqueues the nodes that are now
ready. This repeats until the execution reaches a terminal state.

### Repository layout

```
cmd/cocon/          binary entry point
internal/cli/       command tree, server roles, config, logging
internal/api/       HTTP handlers and middleware
internal/workflow/  definition format, parsing, version IDs
internal/engine/    graph · planner · registry · runner (workers, sweeper)
internal/nodes/     built-in nodes
internal/store/     pgx + sqlc, migrations, RLS, node-run queue
pkg/sdk/            public node SDK
api/openapi.yaml    API contract
docs/               spec, engine design, ADRs, guides
spikes/             time-boxed experiments (queue, sandbox)
```

## Writing a node

Every node implements one small interface from `pkg/sdk`, a separate Go
module (`cocon.xebi.io/pkg/sdk`, standard library only, still v0):

```go
type Node interface {
    Describe() Description
    Execute(ctx context.Context, in Input, out Output) error
}
```

Most nodes process one item at a time, and `sdk.PerItem` does the looping,
lineage and per-item error handling for you. Nodes always see numbers as
`json.Number` (use `sdk.Int64`/`sdk.Float64`), and their `Params` JSON Schema
is enforced when a workflow is saved. Here is a trimmed version of the
built-in Set node:

```go
func (Set) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
    return sdk.PerItem(ctx, in, out, func(_ context.Context, in sdk.Input, i int, it sdk.Item) ([]sdk.Item, error) {
        var fields map[string]any
        if err := in.ParamInto("fields", i, &fields); err != nil {
            return nil, sdk.Permanent(err) // not retried
        }
        res := map[string]any{}
        maps.Copy(res, it.JSON)
        maps.Copy(res, fields)
        return []sdk.Item{{JSON: res}}, nil
    })
}
```

Errors are classified with `sdk.Retryable` or `sdk.Permanent`. Retries follow
the node's `settings.retry`. See the [SDK docs](docs/architecture/modules/sdk.md)
for details.

## Documentation

The docs are written as code and live in [`docs/`](docs/). They are versioned
with the source and checked in CI with [Ma'at](docs/meta/maintenance.md).

- [Product spec](docs/SPEC.md): vision, scope, data model, access model, roadmap, decision log
- [Engine design](docs/ENGINE.md): persistence, graph semantics, worker runtime, durability
- [Architecture overview](docs/architecture/overview.md) and module pages
- [Architecture Decision Records](docs/decisions/README.md): the record of why things are built this way
- [Deployment](docs/guides/deployment.md) · [Operations](docs/guides/operations.md) · [Development](docs/guides/development.md) · [Testing](docs/guides/testing.md) · [Configuration](docs/reference/configuration.md) · [Environment](docs/reference/environment.md)

AI coding agents should start from [`AGENTS.md`](AGENTS.md) and [`docs/llms.txt`](docs/llms.txt).

## Development

```bash
task test         # all tests, with -race (integration tests use testcontainers and need Docker)
task test:unit    # unit tests only
task lint         # go vet + golangci-lint
task generate     # regenerate sqlc code
task docs         # maat sync && maat check
```

Every change goes through a typed branch (`feature/`, `fix/`, `docs/`,
`chore/`, `refactor/`, `spike/`) and a pull request into `main`. Commits follow
[Conventional Commits](https://www.conventionalcommits.org/). Docs are updated
in the same change as the code. The
[development guide](docs/guides/development.md) has the full workflow.

## Roadmap

| Slice | Content |
|---|---|
| **0: Foundations** ✅ | Repo, CI, Compose, migrations, RLS skeleton, CLI, queue and sandbox spikes |
| **1: Pilot** ✅ | Engine, typed items, expressions, Code node, ~15 nodes, versions with draft/publish/rollback, tenants/projects/RBAC basics, credentials |
| **2: Production use** ✅ | Webhooks, schedules, durable waits and approvals, error workflows, sub-workflows, retention, binary data, utility nodes, declarative nodes (Slack) |
| **3: Agent-ready** ✅ | Workflows as code (files, CLI, CI), test fixtures and dry runs, MCP server with capability-scoped tokens, audit log, approval policies |
| **4: Glue work** ✅ | Workflow state and pagination for incremental syncs, deduplication, a review view; OAuth2 client credentials, SMTP, IMAP, S3, SFTP, LLM node (bring your own key) |
| **5: Binary data & crystallization** (in progress) | Binary data in fixtures, Split Out and the Code node ✅; agents act through cocon with traces ✅; then workflows proposed from traces, promotion on evidence, regression flags |
| **Launch readiness** (in progress) | Production deployment ✅ (signed image, Compose with TLS and backups, Helm, systemd, operations guide); client tooling ✅ (signed binaries, Homebrew, `cocon login`, GitHub Action, MCP configs); next a reproducible agent demo ([plan](docs/reference/launch-readiness.md)) |
| **5c: Review UI** | SvelteKit review and observability UI (diffs, executions, approvals, credentials, audit), then the OAuth2 authorization-code flow and Microsoft 365 |
| **6: Teams & ecosystem** | Groups, SSO (OIDC), fork/reference, WASM plugins, the cocon Agent, NATS |

## Contributing

This is currently a solo, pre-1.0 project, and the design moves quickly.
Issues with feedback, questions and ideas are very welcome. Before you open a
larger pull request, please open an issue first so we can discuss it.

Found a security issue? Please report it privately as described in
[SECURITY.md](SECURITY.md), not in a public issue.

## License

cocon is licensed under the [GNU Affero General Public License v3.0](LICENSE)
(AGPL-3.0). You can self-host and modify it freely. If you offer a modified
version to users over a network, you must publish your changes under the same
license.

The node SDK in [`pkg/sdk`](pkg/sdk) is its own Go module and is licensed
under the [Apache License 2.0](pkg/sdk/LICENSE). Nodes and plugins built against it can
use any license, including a proprietary one.

The reasoning is in [ADR 0017](docs/decisions/0017-licensing.md).
