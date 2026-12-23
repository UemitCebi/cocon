---
title: Development guide
status: current
summary: How to set up, run, and contribute to the project locally.
related_code:
  - CONTRIBUTING.md
  - CODE_OF_CONDUCT.md
  - .github/ISSUE_TEMPLATE
  - .github/pull_request_template.md
---

# Development guide

For a first pull request, see the [contributor guide](../../CONTRIBUTING.md)
and [Code of Conduct](../../CODE_OF_CONDUCT.md). The [issue forms](../../.github/ISSUE_TEMPLATE)
and [PR template](../../.github/pull_request_template.md) show what to include.
Report vulnerabilities through [SECURITY.md](../../SECURITY.md).

## Prerequisites

- Go (version from `go.mod`; with `GOTOOLCHAIN=auto` the right toolchain is downloaded automatically)
- Docker with Compose v2
- [Task](https://taskfile.dev) (`brew install go-task`)
- [sqlc](https://sqlc.dev) for regenerating queries (`brew install sqlc`)
- [golangci-lint](https://golangci-lint.run) v2 (`brew install golangci-lint`)
- [Ma'at](../meta/maintenance.md) (`maat`) for documentation checks

## Setup

```bash
task up                  # Postgres + migrations + cocon in Docker, API on :8080
curl localhost:8080/readyz
open http://localhost:8080/ui/   # review view: log in with tenant, email and password
```

Nodes cannot reach private networks unless allowed. To let workflows use a
database in the compose network (for example the compose Postgres as a
warehouse), start with `COCON_HTTP_ALLOWED_CIDRS=172.16.0.0/12 task up`.

Running cocon on the host instead (faster edit loop):

```bash
cp .env.example .env
docker compose up -d postgres
task migrate
task run
```

`task` without arguments lists all tasks. After changes to `deploy/postgres/` (e.g. new roles), recreate the local database with `task reset && task up`.

## Everyday workflow

### Branches and pull requests

`main` is protected by convention: never commit to it directly. Every change goes through a branch and a pull request into `main`.

| Prefix | Use for |
|---|---|
| `feature/` | new functionality |
| `fix/` | bug fixes |
| `docs/` | documentation-only changes |
| `chore/` | tooling, CI, dependencies |
| `refactor/` | behaviour-preserving restructuring |
| `spike/` | time-boxed experiments; results land as an ADR, code may be discarded |

Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/) (`feat:`, `fix:`, `docs:`, `chore:`, `refactor:`, `test:`).

Before opening a PR: `maat sync && maat check` must pass, and docs are updated in the same change (see AGENTS.md).

For a new JSON API node, follow the [connector contribution guide](contribute-connector.md).

## Coding conventions

- **Module path:** `cocon.xebi.io` (vanity import path, served from [`deploy/vanity/`](../../deploy/vanity/README.md)); the repository lives at `github.com/UemitCebi/cocon`. Moving the repository only changes the URLs in `deploy/vanity/index.html`; import paths stay. Never import the GitHub path.
- Layout: `cmd/` entry points, `internal/` private packages, `pkg/sdk/` public node SDK. See the [module index](../architecture/overview.md#module-index).
- `gofmt`/`goimports` formatting and `golangci-lint` (`.golangci.yml`) must pass.

## Review UI

Go builds, images and `go install` use the committed assets. To change
the review UI use Node from `web/.node-version` and pnpm from
`web/package.json`. From the repository root run

```sh
cd web
pnpm install --frozen-lockfile
pnpm generate
pnpm check && pnpm lint && pnpm test && pnpm build
pnpm exec playwright install chromium firefox webkit
cd ..
work=$(mktemp -d)
COCON_HTTP_ALLOWED_CIDRS=127.0.0.1/32 test/action/start-server.sh "$work" >/dev/null
pnpm --dir web e2e
test/action/start-server.sh "$work" stop
```

The test helper owns the disposable Docker container `cocon-action-test-pg`
and ports 15433 and 18090. Do not run the Action test concurrently.
Commit the schema and `internal/ui/dist` with source changes. Rebuild the
Go binary before inspecting `/ui/` in both themes. Browser tests save
screenshots in `web/test-results/`.

### Workflow versions, execution recovery and regression flags

Open **Workflows**, select a draft, compare it against the published version and publish after review. Use **Run published version** for a manual run. Select a node to inspect outputs. Retry starts a new execution on the original version. Downstream effects may repeat. Clear a regression only after ruling out a workflow fault.

### Project governance

Test credential replacement with disposable data. Verify the form starts empty, the token disappears after Done, and the audit log contains no credential data. The browser suite uses the disposable ci tenant.

### Capture README screenshots

With the disposable browser-test server above running, use
`README_SHOTS=1 pnpm --dir web e2e screenshots.spec.ts --project=chromium`
once on a fresh database. The test starts a fake receipt service on
127.0.0.1:18091, records three agent calls, requests publication with
their fixtures, approves the draft and runs it. Only this test environment
needs loopback access. The two PNGs under `docs/assets/` include real run
IDs and timestamps, so regeneration changes the files.

The OAuth browser suite uses a second loopback service on port 18092.
It checks PKCE, consent, denial, concurrent runs and refresh-token
rotation without a cloud account. Run `pnpm --dir web e2e oauth.spec.ts`
with the same disposable test server.

With the disposable server above running, use
`pnpm --dir web e2e operator.spec.ts --project=chromium` for the
operator trial. It needs loopback port 18093 for a shop that deliberately
rejects a refund. The printed time measures browser automation after
bootstrap and excludes installation.
