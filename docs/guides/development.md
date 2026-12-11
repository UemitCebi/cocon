---
title: Development guide
status: current
summary: How to set up, run, and contribute to the project locally.
---

# Development guide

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
```

Running cocon on the host instead (faster edit loop):

```bash
cp .env.example .env
docker compose up -d postgres
task migrate
task run
```

`task` without arguments lists all tasks. After changes to `deploy/postgres/init/` (e.g. new roles), recreate the local database with `task reset && task up`.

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

## Coding conventions

- **Module path:** `github.com/UemitCebi/cocon`. Before the node SDK (`pkg/sdk`) is published for third parties, the path moves to a vanity import path on a domain we control, so it no longer depends on the GitHub owner. Until then a rename is a search-and-replace.
- Layout: `cmd/` entry points, `internal/` private packages, `pkg/` (later) public SDK only. See the [module index](../architecture/overview.md#module-index).
- `gofmt`/`goimports` formatting and `golangci-lint` (`.golangci.yml`) must pass.
