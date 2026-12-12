---
title: cli module
status: current
summary: The cocon binary — command tree, server roles, configuration loading and logging.
related_code:
  - cmd/cocon
  - internal/cli
  - internal/config
  - internal/logging
  - internal/version
---

# cli

## Responsibility

Entry point of the single binary ([ADR 0002](../../decisions/0002-go-single-binary.md)).
Parses commands, loads configuration from the environment, builds the logger
and starts the requested server roles with graceful shutdown on SIGINT/SIGTERM.

## Key files

- `cmd/cocon/main.go` — signal-aware context, runs the root command.
- `internal/cli/root.go` — command tree (`serve`, `migrate`, `version`).
- `internal/cli/serve.go` — role selection; runs roles concurrently in an errgroup.
- `internal/cli/migrate.go` — `migrate up|down|status`.
- `internal/config` — environment configuration ([reference](../../reference/environment.md)).
- `internal/logging` — slog JSON/text logger.
- `internal/version` — version/commit injected via `-ldflags -X cocon.xebi.io/internal/version.Version=…` (Dockerfile, Taskfile).

## Interfaces / contracts

- `cocon serve --role=api|worker|scheduler|all` (default `all`). `worker` runs an engine worker (registry with `core.All()`), `scheduler` runs the crash sweeper; `all` runs api, worker and scheduler in one process. The registry holds the core nodes, the HTTP node (netguard client), the Postgres node (netguard dialer), the Code node and their credential types; the engine gets a credential vault (warning if `COCON_MASTER_KEY` is missing). The connection pool is sized to worker concurrency + 8 unless `COCON_DATABASE_MAX_CONNS` is set.
- `cocon migrate up|down|status` connects via `COCON_MIGRATION_DATABASE_URL`.
- Exit code 1 on any error; errors are printed once to stderr.

## Gotchas

- `serve` requires a reachable database at startup (fails fast).
- Command output goes to `cmd.OutOrStdout()` via `fmt.Fprint*`; golangci-lint's errcheck ignores these writes on purpose (`.golangci.yml`).
