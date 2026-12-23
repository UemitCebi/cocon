---
title: Launch readiness audit and roadmap
status: current
summary: Where cocon stands against self-hosted automation peers and agent-tool layers, scored separately for the operator install story and the engineer install story, and the ordered roadmap (impact/effort) that closes the gap to a launchable server product.
related_code:
  - Dockerfile
  - compose.yaml
  - deploy/postgres/roles.psql
  - internal/cli/admin.go
  - internal/cli/client.go
  - .github/workflows/ci.yml
---

# Launch readiness audit and roadmap

**Date:** 2026-12-19, decisions taken 2026-12-20 (§7) · Progress: [launch progress log](../launch/progress.md).

cocon is a **server product**: an operator deploys it once, and people,
teams and agents use it over the HTTP API, the review UI and `/mcp`. The
same `cocon` binary is also the **client** engineers and CI use
(`validate`, `test`, `plan`, `deploy`, `pull`). This audit scores both
install stories separately and orders the work that makes cocon
launchable.

Every milestone ends with two questions:

1. **Operator:** would an operator deploy this for their team after
   10 minutes?
2. **Engineer:** would a senior engineer star it after 60 seconds?

## 1. Summary

The engineering is ahead of the packaging. The engine, governance
(scoped agent tokens, approval policies, audit log, credentials agents
never see, netguard, RLS) and the MCP server are built and tested,
including chaos tests that kill workers mid-run. What an outsider sees
is none of that:

| Area | Today | Verdict |
|---|---|---|
| Reach | 0 stars, no repo description, topics or homepage, no releases, community profile 28 % (README and LICENSE only) | 🔴 invisible |
| Server install | Dev-only `compose.yaml` (fixed passwords, public master key, no TLS, single `all` process); no published image; deployment guide is 46 lines | 🔴 no production path |
| Client install | No binaries; needs Go 1.27 (`go install cocon.xebi.io/cmd/cocon@latest` resolves, untagged) or a clone | 🟠 engineers only |
| First-run UX | Bootstrap prints a 24 h token; owner password, projects, members and agent tokens only via `curl` | 🟠 friction |
| Agent story | `/mcp` with scoped tokens, approvals, audit; guide exists; `claude mcp add` one-liner | 🟢 strong, but undemoed |
| Differentiator | Governance done; crystallization step 1 of 4 done (ADR 0045); all steps and a demo since 2026-12-22 (milestone 6) | 🟡 half-shown |
| UI | Minimal review view at `/ui/` (ADR 0033), stopgap | 🟠 not screenshot-worthy |
| Connectors | HTTP (+pagination, OAuth2 CC), Postgres, Code, Slack, SMTP, IMAP, S3, SFTP, LLM, utilities | 🟡 glue-work core; no SaaS OAuth apps |
| Trust signals | CI, chaos/golden tests, engine benchmarks with a script; no SECURITY.md, threat model, CONTRIBUTING, templates, Scorecard, coverage | 🟠 strong substance, no signals |
| Story | README status block is stale (says connectors "come next"; roadmap table lags SPEC §14), "experimental" banner, "working name" | 🟠 undersells |

**Biggest single lever:** a production Compose bundle plus a first-run
command that ends with a login URL and an MCP endpoint, measured in CI.
Everything after it (demo, GIF, README, launch posts) depends on it.

## 2. Peer benchmark

Facts below are from the peers' public docs, re-checked in December 2026
(see also the landscape in [ADR 0026](../decisions/0026-positioning.md)).
No star counts or other volatile numbers are used.

Markers: *(u)* = could not be confirmed from a primary source; *(k)* = from
earlier reading of official docs, not re-read for this audit. Sources are
listed at the end of this section.

| | License (self-hosted) | Paywalled in self-host | Operator artifacts and dependencies | TLS in official Compose | Engineer story | Agent/MCP story | Worker killed mid-run |
|---|---|---|---|---|---|---|---|
| **cocon** | AGPL-3.0 engine, Apache-2.0 SDK | nothing | dev Compose only today; one binary + Postgres | no (today) | CLI validate/test/plan/deploy/pull, workflows as code | `/mcp`, capability-scoped agent tokens, server-side approval policies, audit of every agent call, credentials never exposed | resumes from the last completed node (checkpoint per node, chaos-tested) |
| **n8n** | Sustainable Use License (fair-code); `.ee.` files under Enterprise License | SSO, team projects, sharing, Git, environments, external secrets, log streaming, audit log | official Compose (Traefik + n8n), SQLite default; Postgres + Redis for queue mode; install script | **yes** (Traefik, ACME) | export/import CLI; Git source control is paid | instance MCP server, per-workflow opt-in, OAuth or API key; agents build workflows since 2.13; no per-call approval or tool-call audit documented | execution marked `crashed` since 2.42.0, no automatic re-run (re-checked 2026-12-21) |
| **Windmill** | AGPL-3.0 core, EE by license key | SAML/OIDC/SCIM, audit logs, external secrets; SSO ≤ 10 users, Git sync ≤ 2 users | official Compose + Caddyfile + `.env`, official Helm; Postgres only | Caddy included, docs recommend TLS outside it | `wmill` CLI, Git sync, `wmill init` writes AGENTS.md, VS Code | instance and workspace MCP endpoints, OAuth/token scopes; approval left to the client; tool-call audit only on the EE login path | zombie job restarted from the start, up to 3 times |
| **Kestra** | Apache-2.0 | SSO, RBAC, multi-tenancy, audit logs, secrets manager, worker groups | official Compose (Postgres), Helm, AWS launch button | no | `kestractl`, Terraform provider | default MCP server per tenant (2.0); OSS has basic auth only, tokens/OAuth are EE; no approvals documented | tasks resubmitted (at least once, duplicates possible) |
| **Temporal** | MIT *(k)* | none, but auth is DIY (default authorizer allows everything) | Helm; sample Compose; Cassandra/MySQL/Postgres + Elasticsearch by default | no | code-first SDKs, `temporal` CLI, dev server | official MCP server is read-only investigation; starting workflows via third-party servers | event-history replay, continues where it stopped |
| **Trigger.dev** | Apache-2.0 | — (self-host lacks checkpoints; auth by magic link + allowlist) | two Compose files (webapp, worker), Helm; Postgres, Redis, ClickHouse, MinIO, a registry; docs warn it is unlikely to be production-ready as is | no | code-first TS, `npx trigger.dev dev/deploy` | remote MCP (cloud) with OAuth scopes and **write tools confirmed in the dashboard by default**; audit not documented | retried from the top of `run()` |
| **Inngest** | SSPL with delayed Apache-2.0 publication | no users or roles in self-host docs | single binary; SQLite default; Postgres + Redis to scale; Helm | no | code-first SDKs, local dev server | MCP on the dev server (no auth); self-hosted production MCP not documented *(u)* | completed steps memoized, failed step retried *(k)* |

**Agent-tool layers** (not workflow servers, but where agents get tools today):

| | Where credentials live | Scoping | Approvals | Audit |
|---|---|---|---|---|
| Standalone MCP servers | in the MCP process's env/config, often on the developer's laptop | whatever the key allows | the client's confirm prompt | none or local logs |
| Docker MCP Gateway | injected by the gateway at call time | profiles choose servers | not documented | logging and call tracing |
| Composio | held by Composio (or BYOC); model gets results, not tokens | per-action allow/deny | not documented | not on the auth docs |
| Arcade | per-user OAuth, just in time | per-tool scopes, per-action authorization | runtime authorization | OpenTelemetry audit logs |
| LangGraph | the app process's environment (tools are functions) | your code | graph interrupts you write | your code; self-hosted Agent Server needs an Enterprise license |

Sources (checked 2026-12-19): n8n [Compose](https://docs.n8n.io/hosting/installation/server-setups/docker-compose/), [community features](https://docs.n8n.io/hosting/community-edition-features/), [MCP](https://docs.n8n.io/advanced-ai/accessing-n8n-mcp-server/);
Windmill [self-host](https://www.windmill.dev/docs/advanced/self_host), [pricing](https://www.windmill.dev/pricing), [MCP](https://www.windmill.dev/docs/core_concepts/mcp);
Kestra [Compose](https://kestra.io/docs/installation/docker-compose), [pricing](https://kestra.io/pricing), [MCP](https://kestra.io/docs/ai-orchestration/mcp-server), [server lifecycle](https://kestra.io/docs/administrator-guide/server-lifecycle);
Temporal [deployment](https://docs.temporal.io/self-hosted-guide/deployment), [security](https://docs.temporal.io/self-hosted-guide/security), [temporal-mcp](https://github.com/temporalio/temporal-mcp);
Trigger.dev [Docker](https://trigger.dev/docs/self-hosting/docker), [remote MCP](https://trigger.dev/docs/mcp-remote);
Inngest [self-hosting](https://www.inngest.com/docs/self-hosting), [MCP](https://www.inngest.com/docs/ai-dev-tools/mcp);
[Docker MCP Gateway](https://docs.docker.com/ai/mcp-catalog-and-toolkit/mcp-gateway/), [Composio auth](https://docs.composio.dev/docs/authentication), [Arcade](https://docs.arcade.dev/en/home/auth/how-arcade-helps), [LangSmith self-hosted](https://docs.langchain.com/langsmith/deploy-to-self-hosted-overview).

### What the peers teach us

- **The governance combination is unclaimed.** Scoped tokens, server-side
  approval, a full audit trail of agent calls and credentials the agent
  never sees: no peer documents all four in its free self-hosted tier, and
  none states that agents never see credentials. This is the headline.
- **Trigger.dev's remote MCP approval is the design to beat:** confirmation
  bound to user, connection, tool and arguments, a short-lived link, and
  an admin page that lists which tools may run without asking. cocon's
  approval policies match this in substance; the UI (milestone 7) should
  match it in polish, and the demo should show it.
- **Multi-user is the common paywall.** SSO, RBAC, multi-tenancy and audit
  are paid in n8n, Windmill and Kestra. cocon ships projects, roles,
  tenants and audit for free; say so in the comparison table.
- **TLS out of the box is rare.** Only n8n's Compose ships it ready
  (Traefik). A Compose bundle with Caddy and automatic TLS, with no edits
  beyond the domain, is a visible edge.
- **Durability claims need a demo.** Windmill and Trigger.dev restart from
  the top, Kestra resubmits (duplicates possible), n8n does not document
  it. Only Temporal and Inngest resume like cocon. "Kill the worker, the
  run continues at the next node" belongs in the GIF.
- **README patterns that work:** a demo video or GIF above the fold
  (Windmill, Kestra), a deploy button (Kestra), and a reproducible
  benchmark chart (Windmill). Comparison prose lives on separate pages
  (Trigger.dev).

## 3. Install stories, scored

### Rubric

Each story is scored on what an outsider must do, counted from the
documentation, so anyone can recount it. Wall-clock time is only
published once a script in this repository measures it (the CI job of
milestone 2).

| Criterion | Good | Bad |
|---|---|---|
| Commands to a working result | ≤ 5 | > 10 |
| Files written by hand | 0 (only `.env` values) | own Compose/SQL/proxy config |
| Secrets generated by hand | 0 (a command generates them) | several, with copy-paste |
| Secure by default | TLS, unique secrets, no public ports but 443 | dev keys, open ports |
| Ends with | a URL, an admin login, an MCP endpoint | a token in a terminal |
| Day-2 covered | backup, restore, upgrade, scale, monitor documented and tested | none |

### Operator: empty VPS to a working multi-user instance

**cocon today: about 14 steps, 3 hand-written files, 4 hand-made secrets.**

1. Install Docker.
2. Clone the repository (no published image).
3. Build the image.
4. Write a production Compose file and a reverse proxy config for TLS (none provided).
5. Edit the passwords in `deploy/postgres/init/01-roles.sql` and keep them in step with the two database URLs.
6. Generate a master key (`openssl rand -base64 32`) and put it into the environment.
7. Set `COCON_PUBLIC_URL`, the blob directory and the metrics address.
8. `docker compose up` (migrations run as a one-shot service).
9. `cocon admin bootstrap --tenant … --email …` inside the container: prints a token valid for 24 h.
10. `curl PUT /v1/me/password` with that token.
11. `curl POST /v1/projects`.
12. `curl POST /v1/users` and memberships for each teammate.
13. Set up backups (nothing provided).
14. Set up monitoring (metrics exist, no dashboards or alerts).

**Target (milestone 2): 4 commands, 0 hand-written files, 0 hand-made secrets, ≤ 10 minutes measured in CI.**

```sh
curl -fsSL https://…/deploy/compose.tar.gz | tar xz && cd cocon   # or git clone + cd deploy/compose
./init.sh cocon.example.com                                         # writes .env with generated secrets
docker compose up -d                                                # Caddy (TLS), api, worker, scheduler, Postgres, backups
docker compose run --rm cocon admin bootstrap --tenant acme --email you@example.com
#   → asks for a password, creates the first project, prints:
#     UI   https://cocon.example.com/ui/
#     MCP  https://cocon.example.com/mcp   (issue an agent token: cocon agent-token create …)
```

Kubernetes operators get the same through the Helm chart with external
Postgres (milestone 2), single-VM operators optionally through a systemd
unit.

### Engineer: install to first deployed workflow

**cocon today: about 8 steps, Go toolchain required.**

1. Install Go 1.27.
2. `go install cocon.xebi.io/cmd/cocon@latest` (or clone and `task build`).
3. Log in with `curl POST /v1/auth/login` (24 h session) or ask an admin for a personal token via `curl POST /v1/me/tokens`.
4. Export `COCON_URL` and `COCON_TOKEN`.
5. Lay out `cocon.json` and `workflows/` by hand (or `cocon pull`).
6. Write the workflow and a fixture.
7. `cocon validate && cocon test && cocon deploy`.
8. Publish in `/ui/` or with `curl`.

**Target (milestone 3): 4 steps, no toolchain.**

```sh
brew install <tap>/cocon            # or install.sh, or a release binary
cocon login https://cocon.example.com
cocon init my-automations && cd my-automations
cocon test && cocon deploy          # publish is approved in the UI
```

Agents need no install: `cocon agent-token create --project … --capability author`
prints a ready-to-paste MCP config for Claude Code, Cursor and others.

### Peer comparison of both stories

Counted from each peer's install docs (§2 sources); "multi-user" means
several people with their own logins and roles, without a paid license.

| | Operator: path to multi-user | Operator effort | Engineer: install to first deploy | Engineer effort |
|---|---|---|---|---|
| **cocon today** | ~14 steps, 3 hand-written files, no TLS | 🔴 high | ~8 steps, Go toolchain | 🟠 medium |
| **cocon target** | 4 commands, TLS, backups, measured in CI | 🟢 low | 4 steps, no toolchain | 🟢 low |
| n8n | 8 documented steps (~11 commands + DNS), TLS included; multi-user projects paid | 🟢 low (single user) | export/import CLI, Git paid | 🟠 medium |
| Windmill | 3 downloads + `compose up` + 3–5 edits; free up to 50 users / 10 SSO | 🟢 low | `wmill` CLI + Git sync | 🟢 low |
| Kestra | 2 commands; single-user basic auth, multi-user paid | 🟢 low (single user) | `kestractl`, Terraform | 🟢 low |
| Temporal | several services + Elasticsearch; auth written in Go | 🔴 high | SDK + dev server (code, not deploy files) | 🟢 low (for developers) |
| Trigger.dev | ~12 steps on two hosts, 6 dependencies, "unlikely production-ready" | 🔴 high | `npx trigger.dev deploy` | 🟢 low |
| Inngest | 1 command; no users or roles | 🟢 low (single user) | SDK + dev server | 🟢 low |

The gap is the operator side: cocon is the only one that is multi-user
and multi-tenant for free, and the hardest to install today. Closing that
gap (milestone 2) puts cocon in a quadrant no peer holds: low operator
effort **and** free multi-user governance.

## 4. Findings that change the plan

These came up in the audit and are not in the original plan, or change it.

1. **First-run UX is code, not docs.** The 10-minute operator path needs
   `cocon admin bootstrap` to set the owner password (prompt or stdin),
   create the first project and print the UI and MCP URLs, and the CLI
   needs `agent-token create` and `login`. Without it every guide ends in
   `curl`. *Pulled into milestone 2 (bootstrap) and 3 (login, agent-token).*
2. **Database roles need a superuser.** `01-roles.sql` creates
   `cocon_queue` and `cocon_auth` with `BYPASSRLS` and hard-codes
   passwords. The production bundle needs an init script that takes the
   passwords from the environment. Whether managed Postgres (RDS, Cloud
   SQL, Azure, Neon, Supabase, Render, Railway) lets a non-superuser
   create `BYPASSRLS` roles is **unverified**; it decides the Helm
   "external Postgres" story and every one-click template. *A spike at the
   start of milestone 2; if a provider cannot, document it as unsupported
   rather than weaken the role model.*
   **Spike result (2026-12-20):** works today on Supabase, DigitalOcean,
   Crunchy Bridge, Railway, CloudNativePG, Zalando and Azure PG 16+; fails
   or very likely fails on RDS, Aurora, Cloud SQL, AlloyDB and Aiven
   (their admins have `CREATEROLE` but not `BYPASSRLS`); Heroku and Fly
   Managed Postgres cannot create roles in SQL. Proposed fix, narrower
   than today: [ADR 0047](../decisions/0047-rls-role-policies.md) (role
   policies instead of `BYPASSRLS`), accepted and implemented 2026-12-20: installing needs `CREATEROLE`, not a superuser.
3. **Master key rotation is not implemented.** Tenant keys record the
   master key ID (`internal/credential/vault.go`), but there is no command
   that re-wraps them. The operations guide cannot document rotation
   until `cocon admin rotate-master-key` exists (small, within
   [ADR 0018](../decisions/0018-credentials-and-outbound-http.md)).
   *Added to milestone 2.* Done 2026-12-20 ([ADR 0048](../decisions/0048-master-key-rotation.md)).
4. **SECURITY.md before the operations guide.** An operator guide
   without a way to report vulnerabilities is not credible, and it costs
   minutes. *Pulled forward from milestone 9 into milestone 2.* Done
   2026-12-20 (GitHub private vulnerability reporting).
5. **The roadmap order changes.** SPEC D35 puts crystallization (5b) and
   the SvelteKit UI (5c) next; this plan puts deployment, client tooling,
   the demo and the README first. That is a product decision, recorded as
   **D36** in SPEC §15 and §14 in the first PR (no ADR is contradicted).
6. **Community nodes need a decision first.** A "template repo for
   community nodes" (step 8) conflicts with
   [ADR 0025](../decisions/0025-declarative-nodes.md) (declarative
   definitions are built into the binary in v1) and
   [ADR 0010](../decisions/0010-node-tiers-wasm-plugins.md) (WASM plugins
   are slice 6). Options: a contribution template for declarative
   definitions merged into the repo (no ADR change), or loading
   declarative definitions from a directory at startup (new ADR).
   *Decision needed, see §7.*
7. **The README undersells and is stale.** Its status block says
   connectors "come next" (they shipped) and its roadmap table lags
   SPEC §14. A two-line fix ships with milestone 1's first PR; the full
   rewrite stays in milestone 5, after the GIF exists.
8. **Repo metadata is the cheapest reach.** Description, topics and
   homepage cost minutes and decide whether GitHub search and topic pages
   ever show cocon. *Drafts move forward from step 10 to milestone 1; you
   apply them.*

## 5. Roadmap

Ordered by impact over effort, respecting dependencies. Effort: S (one PR,
≤ 1 day), M (2–4 PRs), L (multi-week). Every PR passes `task lint`,
`task test` and `task docs` and updates its docs.

| # | Milestone | Impact | Effort | Depends on | Blocked on you |
|---|---|---|---|---|---|
| 1 | Audit, progress log, repo metadata drafts, README status fix | M | S | — | apply description/topics |
| 2 | Server deployment | **H** | L | 1 | first image push to ghcr.io |
| 3 | Client tooling | H | M | 2 (server to log in to) | first tag, tap repo |
| 4 | 5-minute wow: demo + GIF | **H** | M | 2, 3 | — |
| 5 | README + docs site | **H** | M | 4 (GIF) | Pages settings |
| 6 | Crystallization steps 2–4 | H (differentiator) | L | — (can interleave) | — |
| 7 | Review UI (SvelteKit), then OAuth2 auth code | H | L | 6 for its views | — |
| 8 | Connectors (M365, Google, Stripe, Notion, Linear, GitHub) | M | L | 7 (auth code) | community node decision |
| 9 | Trust signals | M | M | 2 (benchmarks on deployed stack) | Scorecard, repo settings |
| 10 | Launch kit (drafts) | H at launch | M | all | name, domain, date, posting |

### Milestone 1: audit and groundwork (this PR and one more)
- This document and `docs/launch/progress.md`.
- SPEC: D36 roadmap order, §14 updated.
- README: correct the status block and roadmap table (no rewrite yet).
- `docs/launch/repo-metadata.md`: description, topics, homepage proposal.

### Milestone 2: server deployment
One PR each, in this order:
1. ✅ **Spike: managed Postgres roles** (finding 2); result and proposed [ADR 0047](../decisions/0047-rls-role-policies.md). Implemented: role policies bound to `current_user`, all integration tests on a `CREATEROLE`-only admin.
2. ✅ **Image pipeline** ([ADR 0046](../decisions/0046-release-artifacts.md)): multi-arch (amd64, arm64) build with buildx on the existing distroless static non-root image, SBOM (Syft or BuildKit attestation), cosign keyless signing, provenance; CI builds on every PR, pushes nowhere until you approve the first push.
3. ✅ **First-run UX:** `cocon admin bootstrap` sets the password (prompt or `--password-stdin`), creates a first project, prints UI and MCP URLs; idempotent role/DB init script that reads passwords from the environment.
4. ✅ **`deploy/compose/`:** Caddy with automatic TLS, Postgres 18 with a persistent volume, separate `api`, `worker` and `scheduler` services, health checks, env-file secrets, a backup service (scheduled `pg_dump` with retention), `.env.example` with every key explained, `init.sh` that generates secrets; only 80/443 published, metrics on the internal network.
5. ✅ **CI job "from scratch"** (`.github/workflows/install.yml`, `test/install/install-test.sh`): brings the bundle up on a clean runner (Caddy internal CA), bootstraps, deploys and runs a workflow over the API, restores a backup into a fresh database and checks the run is there, and records the elapsed time as a job summary. This is the source of every published install-time number.
6. ✅ **`cocon admin rotate-master-key`** (finding 3; [ADR 0048](../decisions/0048-master-key-rotation.md)): re-wraps tenant keys while every process reads both keys, `deploy/compose/rotate-master-key.sh`, covered by the install test.
7. ✅ **`deploy/helm/`** ([ADR 0049](../decisions/0049-helm-chart.md); kind test `test/helm/helm-test.sh`, CI job `helm`): api/worker/scheduler Deployments, HPA for workers, external Postgres, secrets, ingress, migration Job; `helm lint` and chart-testing on kind in CI.
8. ✅ **systemd unit** for single-VM installs (`deploy/systemd`: sandboxed `cocon.service` + `cocon-migrate.service`; tested on Debian 12 by `test/systemd/systemd-test.sh`).
9. ✅ **Operations guide** (`docs/guides/operations.md`, troubleshooting guide, `deploy/monitoring` dashboard and alerts with promtool tests, chart `metrics.prometheusRule`, `SECURITY.md`): rewrite `docs/guides/deployment.md` (install, bootstrap, TLS/proxy, key management and rotation, tested backup and restore, upgrades and migrations, scaling workers, monitoring with Grafana dashboards and Prometheus alerts shipped as JSON/YAML, hardening checklist, troubleshooting). Plus `SECURITY.md` (finding 4).

**Exit:** the CI job is green and under 10 minutes; a person who has
never seen cocon follows the guide on a fresh VPS without asking.

### Milestone 3: client tooling
- ✅ GoReleaser ([ADR 0050](../decisions/0050-cli-release.md)): binaries for linux/macOS/windows × amd64/arm64, checksums, signed; Homebrew cask into a tap; `install.sh`; release workflow triggered by your tag; snapshot built and installed in CI.
- ✅ `cocon login <url>` ([ADR 0051](../decisions/0051-cli-login.md); prompts, stores a personal token in the user config directory with mode 0600, `COCON_URL`/`COCON_TOKEN` still win), `cocon init`, `cocon agent-token create` printing MCP configs.
- ✅ GitHub Action (`validate`, `test`, `deploy`; [guide](../guides/github-action.md)) in this repository, used by `examples/github-sync` in CI.
- ✅ `docs/guides/agents-mcp.md`: copy-paste configs for Claude Code, Cursor, VS Code, Windsurf, Codex and generic Streamable HTTP clients.

**Exit check (2026-12-20).** *Would a senior engineer star it after 60
seconds?* **Not yet, but the reasons left are packaging, not engineering.**
What 60 seconds now shows: install without a toolchain (Homebrew,
`install.sh`, archives for six platforms, checksummed and cosign-signed),
four commands from install to a deployed, tested workflow, MCP configs
for six client types printed by the CLI, a GitHub Action, and CI that
proves every install path (Compose, Helm, systemd, `install.sh`, the
Action). What still costs the star:
1. ~~**No release yet.**~~ Fixed 2026-12-21: v0.1.0 is released (binaries,
   Homebrew cask, image), so the Quick start works as written.
2. **Nothing to see in 10 seconds.** The README opens with prose and a long
   feature table; the differentiator (agents act only within scoped,
   approved, audited limits, and never see credentials) is not shown.
   Milestone 4 (demo and GIF) and 5 (README rewrite) address it.
3. **No comparison with sources** in the README yet (milestone 5).

The engineer story itself now meets its target: 4 steps, no toolchain
(once released), versus about 8 with Go before.

### Milestone 4: the 5-minute wow
- ✅ `examples/agent-demo/` ([README](../../examples/agent-demo/README.md); CI workflow `demo`): the Compose bundle plus a seeded fake API, a scripted agent session over MCP (build, test, deploy a workflow), a person approving in `/ui/`, and a worker killed mid-run while the execution completes.
- ✅ A VHS tape that records it reproducibly (`examples/agent-demo/demo.tape`, `task demo:gif`); the README hero GIF (`docs/assets/agent-demo.gif`, 128 KB, 27 s at 2× speed) is generated from it, never hand-edited.

**Exit check (2026-12-21).** *Would an operator deploy this for their
team after 10 minutes?* **Yes, for a team trial.** One command
(`examples/agent-demo/demo.sh`, about 40 s after the image build) runs
the production Compose bundle, not a dev setup, and shows what an
operator has to trust: credentials agents never see, agent tokens
limited to what they were given, publishing gated by a person, every
agent call audited (the refused one included), and a run that survives
losing every worker with its side effect done exactly once. The
[deployment guide](../guides/deployment.md) (milestone 2) covers the step
from trial to production. ~~One gap: the demo builds the image from a
checkout, because `crashRecoveries` is newer than v0.1.0.~~ Fixed
2026-12-21: v0.2.0 is released and `demo.sh --image
ghcr.io/uemitcebi/cocon:0.2.0` runs it with no Go or build step.

*Would a senior engineer star it after 60 seconds?* **Closer, not yet.**
The 27-second GIF now opens the README and shows the differentiator
instead of describing it. What still costs the star is the page around
it: prose and a long feature table under the GIF, no comparison with
sources, no docs site. That is milestone 5.

### Milestone 5: README and docs site
- ✅ README for a 10-second skim (116 lines): one-line pitch ("The self-hosted automation server your AI agents can't misuse", from §6), GIF, three differentiators, "Deploy the server" and "Connect your team and agents", a comparison table with n8n, Windmill, Kestra, Temporal, Trigger.dev and Inngest where every cell links its source (re-checked 2026-12-21), an honest status line. The feature table moved to [features](features.md); the repository layout and the node example to the [architecture overview](../architecture/overview.md).
- ✅ Docs site from `docs/` at <https://cocon.xebi.io/> with three paths: operators, engineers, agent builders ([how it is built](../meta/maintenance.md#the-docs-site): MkDocs Material on a Cloudflare Worker, sharing the domain with the Go vanity import; links outside `docs/` rewritten to GitHub, strict build in CI; first planned for GitHub Pages, moved so the domain no longer depends on a home server; the long feature table moved to [features](features.md)).

**Exit check (2026-12-21).** *Would an operator deploy this for their
team after 10 minutes?* **Yes, for a team trial, and the way there is
now one click from the README.** "Deploy the server" is four commands
on the README's first screen; the operators' path on the docs site
leads from the one-command demo to Compose, Helm or systemd (each
installed from scratch in CI) and the operations checklist. What an
operator still has to accept: a solo, pre-1.0 project, and a review
view instead of a full UI.

*Would a senior engineer star it after 60 seconds?* **Yes for those who
put agents near production systems; that is the audience.** The first
screen now says what it is and why it is different (agents never see
credentials; scoped, approved and audited actions; runs that survive
losing every worker), shows it in a 27-second GIF, and backs the claim
with a comparison where every cell links the vendor's own page: no peer
documents server-side approval of agent actions together with an audit
log in its free self-hosted edition (Trigger.dev comes closest, with
dashboard confirmations but no documented audit log). What can still
cost the star: no full UI yet (milestone 7), no reproducible benchmarks,
threat model or contribution docs (milestone 9), and a working name.
The docs site goes live once the Cloudflare Worker serves `cocon.xebi.io`.

### Milestone 6: crystallization steps 2–4
Per [ADR 0045](../decisions/0045-crystallization.md): `propose_workflow`,
promotion with traces as evidence, regression flags and fallback, each
with fixtures, docs and a demo scenario on the deployed bundle. Can
interleave with milestones 3–5 when they wait on you.
- ✅ `propose_workflow` (ADR step 2, #118): at least 3 alike traces of a task become a linear draft with one fixture per trace and a report.
- ✅ Promotion on evidence (ADR step 3, #119): the approval shows the traces and the fixture results cocon ran itself; the published workflow owns the task.
- ✅ Regression flags (ADR step 4, #120): a failing workflow is flagged, the project is notified, agents fall back to `call_node`.
- ✅ `examples/agent-demo/crystallize.sh` ([README](../../examples/agent-demo/README.md#second-scenario-repeated-work-becomes-a-workflow); CI workflow `demo`): the whole cycle on the Compose bundle, every claim checked.

**Exit check (2026-12-22).** *Would an operator deploy this for their
team after 10 minutes?* **Yes, for a team trial, with one more reason
to.** The install is unchanged. New is what it gives an operator over
time: agent work that repeats turns into workflows a person has
approved on evidence, and a workflow that stops working says so in the
audit log, in `/ui/` and through a notification. Limits they will meet:
only linear workflows are proposed (loops and branches are reported, not
built), and agents have to work through `call_node` with stable task
names. Released in v0.3.0 (2026-12-22).

*Would a senior engineer star it after 60 seconds?* **Same answer as
after milestone 5, with a stronger reason.** The
second differentiator now exists and can be checked in one command:
three refunds by hand, a proposed workflow, an approval, then 1 tool call
instead of 3. Since v0.3.0 the README names it as the fourth
differentiator with its own GIF. Still open: no full UI (milestone 7), no benchmarks,
threat model or contribution docs (milestone 9), the working name.

### Milestone 7: review UI, then OAuth2 authorization code
Completed on main, 2026-12-22. The binary serves the review UI at
`/ui/`. The [OAuth2 flow](../guides/oauth2.md) ran against a fake
provider in CI. Live Microsoft 365 integration follows in milestone 8.

*Would an operator deploy it for their team after 10 minutes?*
**Yes for a team trial from main.** The [operator test](../../web/tests/operator.spec.ts)
starts with a bootstrapped account. In the browser the operator creates
a project, stores a credential, requires review and issues a scoped token.
An agent submits a draft. The reviewer can see which credential the request
will use, approve it, run it, find the shop's HTTP 422 and missing refund
reason, locate the retry action and check the audit log. For the approval
benchmark in §2, the strongest evidence is what the reviewer can check
before clicking. The [example request](../assets/approval.png) pairs three
recorded calls with three passing fixture results and the proposed change.
A direct usability comparison with Trigger.dev remains untested.

One local automated run took 13 seconds including a cached build, database
startup and cleanup, with 3.46 seconds from login to audit in Chromium.
That leaves room for reading on a prepared machine. A first-time operator's
pace, cold downloads and production TLS setup remain unmeasured. Teams
using the pinned v0.3.0 image still get the earlier view. Use the
[checkout demo](../guides/start-operators.md) to evaluate this version.

*Would a senior engineer star it after 60 seconds?*
**Yes for engineers deciding how to let agents call production systems.**
The README's 27-second worker-loss demo leaves time to inspect the approval
evidence and [execution graph](../assets/execution.png) side by side.
A reader can see both the human decision and where to investigate a run.
This is an editorial judgment. We have no measured star conversion.
Engineers evaluating connector breadth, throughput or the threat model
still need the work in milestones 8 and 9.

### Milestone 8: connectors
Microsoft 365 then Google (D17), Stripe, Notion, Linear, GitHub, each
with a fixture and an example; the LLM node already exists (BYOK). The
community node approach follows the decision in §7.

**Microsoft 365 assessment (2026-12-22).** Teams, Outlook, Drive and
Excel are implemented on main. The [examples](../../examples/microsoft/README.md)
include a Drive-to-Teams workflow. Six fixtures passed against a local
server with disconnected credentials, including rejection of invalid CSV
data before posting. Fake provider tests cover delegated authorization
and refresh. No real tenant was used. Live consent, permissions, refresh,
reads, writes and an agent-authored publication with human approval
remain unverified. Keep the Microsoft launch assessment open until the
[trial](../../examples/microsoft/README.md#drive-to-teams-approval-trial)
has evidence.

**Connector assessment (2026-12-22).** [Google Workspace](../../examples/google/README.md)
covers Sheets reads and appends, Drive metadata and Gmail reads using
[ADR 0056](../decisions/0056-google-oauth.md). The [service connectors](../../examples/services/README.md)
read Stripe PaymentIntents, Notion pages and child blocks, and Linear
and GitHub issues. The [contribution guide](../guides/contribute-connector.md)
includes a tested template. All 13 pinned fixtures across 12 workflows
passed locally. CI runs them against a disposable server. Local provider
tests verify requests and response mapping. Real provider behavior,
consent and account-specific permissions remain unverified.

### Milestone 9: trust signals
Reproducible benchmarks (throughput, latency, crash recovery,
multi-tenant isolation) with scripts; threat model; CONTRIBUTING,
CODE_OF_CONDUCT, issue and PR templates, "good first issue" drafts;
OpenSSF Scorecard; coverage badge.

**Assessment (2026-12-23).** *Would an operator deploy it for their
team after 10 minutes?* **Yes, for a trial.** The [operator path](../guides/start-operators.md)
and [threat model](../architecture/threat-model.md) explain what to run
and which boundaries to review. In the [deployed trial](benchmarks.md#deployed-baseline),
all 15 cross-tenant read probes returned 404. After worker loss, a Wait
finished in 42.2 seconds and an interrupted POST reached the receiver
once. Before production, rehearse [restore](../guides/operations.md)
and decide how to reconcile interrupted writes. One observation cannot
guarantee exactly-once delivery.

*Would a senior engineer star it after 60 seconds?* **Yes, for someone
evaluating durable agent workflows.** The [README](../../README.md)
pairs an approval and worker-loss demo with a reproducible result of
569 minimal executions/s on one worker. The workload matters. Fanout
varied between trials. The [coverage breakdown](../guides/testing.md#go-coverage)
shows the SDK at 26.5% against 60.9% combined, making SDK tests a
priority. The [contributor guide](../../CONTRIBUTING.md) and templates
give prospective contributors a starting point.

**Dependency assessment (2026-12-23).** The [first Scorecard report](https://github.com/UemitCebi/cocon/actions/runs/51310947738)
at `4fa983f` scored 3.6/10. The 12 advisory matches break down as follows.

| Advisory IDs | Exposure at baseline | 9.7 change |
| --- | --- | --- |
| GO-2026-7051, GO-2026-7052 | On Go 1.27.5, govulncheck found a call for 7051 and an imported package for 7052 in the root module. | Require Go 1.27.5 and update x/net to v0.64.0. |
| GO-2026-6865, GO-2026-6974, GO-2026-6975, GO-2026-5932 | The isolated queue experiment recorded older compress, OpenTelemetry and x/crypto versions. Its source scan found no affected calls. | Update compress to v1.20.4, OpenTelemetry to v1.48.0 and x/crypto to v0.60.0. |
| GHSA-pfhg-q3qv-9q6r, GHSA-27mw-82g8-phjj, GHSA-3r8g-jcqq-3p5j, GHSA-6cf5-gc4q-fm3x, GHSA-pxg6-pf52-xh8x | The review UI uses a static fallback without enhanced forms, remote functions or a Kit server. Kit and cookie still enter the build tree. | Upgrade Kit to 3.6.0 and the static adapter to 4.0.2, bringing cookie 2.0.2. |
| GHSA-jg5c-8mvg-5wph | The critical pnpm finding affects dependency installation on development and CI machines. | Pin pnpm 12.30.1 and regenerate the lockfile. |

Use the [dependency checks](../guides/testing.md#dependency-checks) to
reassess the branch. A patched source tree does not update existing binaries.

**Still open.** Review the next report after merge. The default workflow
token is read-only, but CI and Ma’at lack explicit permissions. Branch
protection remains a maintainer decision.
The [five starter issues](../launch/first-issues.md) await a maintainer
decision on filing. The live Microsoft trial remains outstanding.

### Milestone 10: launch kit (drafts in `docs/launch/`)
Show HN, r/selfhosted, r/golang, the blog post "Why agents shouldn't hold
your credentials", list PRs to target (awesome-selfhosted needs a release
and a working demo), one-click templates (Railway, Render, Fly,
DigitalOcean; gated by finding 2), naming shortlist with domain, image
and package availability.

## 6. Positioning for the 60-second test

The one line has to say what it is, who it is for and why it is
different. Candidates (you choose, milestone 5 uses it):

- "The self-hosted automation server your AI agents can't misuse."
- "Agents decide, cocon executes: durable workflows with scoped tokens, approvals and an audit log; your agents never see a credential."
- "Self-hosted workflows for engineers and their agents, with credentials the agents never see."

"cocon for X" in a stack: **cocon for agent actions** (what agents may
do in your systems, and the record of what they did).

## 7. Decisions (taken 2026-12-20)

All five recommendations were accepted.

1. **Roadmap order (D36):** deployment, client, demo and README come before crystallization steps 2–4 and the UI; crystallization interleaves while milestones wait on the maintainer. Recorded in SPEC §14 and §15.
2. **Community nodes:** a contribution template for declarative definitions merged into this repository; no ADR change. Loading definitions from a directory (new ADR) only after launch, if contributors ask.
3. **Registry and tap names:** `ghcr.io/uemitcebi/cocon` and a `UemitCebi/homebrew-tap` repository; renamed with the project if the name changes.
4. **Status wording:** "experimental" becomes "pre-1.0: formats may change between minor versions" once milestone 2 is green.
5. **Name:** `cocon` stays through milestones 2–9; the naming shortlist comes with milestone 10, before the first public release.

Still reserved to the maintainer: the final name, domain, launch date, public posts, tags and releases, the first push to a public registry, and repository settings.

## 8. Scope this audit did not cover

Pricing, hosted SaaS, and the AGPL choice
([ADR 0017](../decisions/0017-licensing.md)) are out of scope; none of
the milestones depends on them.
