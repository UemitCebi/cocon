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
- `internal/cli/root.go` — command tree (`serve`, `migrate`, `run`, `admin`, `login`, `logout`, `init`, `agent-token`, `validate`, `plan`, `deploy`, `pull`, `test`, `version`).
- `internal/cli/repo.go` — workflow repositories ([ADR 0027](../../decisions/0027-workflows-as-code.md)): `loadRepo` reads the optional `cocon.json` (`Manifest`, strict) and `workflows/**/*.json` (keys from paths). `placeholders` resolves portable references to stand-in IDs for offline compilation.
- `internal/cli/client.go` — `apiClient` for the server API: `--url`/`COCON_URL`, `COCON_TOKEN`, then the stored login (the token only for its own server), JSON requests, `apiError`, and `projectID`, which takes a name or an ID.
- `internal/cli/login.go` — `login` and `logout` ([ADR 0051](../../decisions/0051-cli-login.md)): `clientConfig` in `cocon/config.json` of the user config directory (`COCON_CONFIG_DIR`), saved atomically with mode 0600, refused when readable by others; `normalizeServerURL`, `sameServer`, `parseExpiry` (`30d`, `12h`, `never`).
- `internal/cli/initcmd.go` — `init`: `cocon.json`, `workflows/hello.json` (manual trigger → HTTP request → Set) and a fixture that pins the request; refuses existing files.
- `internal/cli/agenttoken.go` — `agent-token create|list|revoke`; `create` resolves `--workflow` keys or names to IDs and prints MCP configurations (`printMCPConfigs`, token read from `$COCON_AGENT_TOKEN` where the client supports it).
- `internal/cli/login_test.go` — offline: URL normalization, expiry, precedence, file modes; `TestLoginToAgentToken` against an API server: wrong password, login (session revoked), re-login (old token revoked), init → test → deploy with the stored login only, agent token whose printed MCP endpoint answers `initialize`, list, revoke, logout.
- `internal/cli/deploycmd.go` — `validate`, `plan`, `deploy`, `pull` (see the [guide](../../guides/workflows-as-code.md)), `printPlan`, and `ExitError` (exit codes other than 1).
- `internal/cli/testcmd.go` — `cocon test` and `checkFixtures` (the offline fixture check of `validate`), `printReport`.
- `internal/cli/testcmd_test.go` — `TestValidateFixtures` (offline) and `TestTestCommand` against an API server with a worker: PASS and FAIL lines, `--key`, JSON output, and `--record` (file written, no overwrite, the result validates).
- `internal/cli/deploycmd_test.go` — `TestValidateRepo` (offline, invalid layouts); `TestDeployCommands` against an API server and Postgres: plan with the detailed exit code, deploy with activation, no changes on replan, an invalid deploy, and a pull that reproduces the repository.
- `internal/cli/admin.go` — `admin bootstrap`, `admin rotate-master-key`.
- `internal/cli/serve.go` — role selection; runs roles concurrently in an errgroup. `newRegistry` registers every built-in node and credential type (core, HTTP, Postgres, Code, LLM, email, S3, webhook, utility, declarative), with HTTP, Postgres, LLM, SMTP and S3 going through the netguard policy.
- `internal/cli/migrate.go` — `migrate up|down|status`.
- `internal/cli/run.go` — `cocon run`: parse the file (`schemaVersion` 1 files are upgraded in memory, ADR 0022), store it as a draft snapshot, start, execute with an in-process worker, print the result.
- `internal/cli/run_test.go` — against a Postgres container: success with exact numbers, workflow reuse, failure output, timeout cancel, invalid file, tenant isolation.
- `internal/config` — environment configuration ([reference](../../reference/environment.md)).
- `internal/logging` — slog JSON/text logger.
- `internal/version` — version/commit injected via `-ldflags -X cocon.xebi.io/internal/version.Version=…` (Dockerfile, Taskfile).

## Interfaces / contracts

- `cocon serve --role=api|worker|scheduler|all` (default `all`). `worker` runs an engine worker (registry with `core.All()`), `scheduler` runs the crash sweeper, the schedule trigger loop (`runner.Scheduler`, every second: schedules, due waits, error workflows), the hourly retention job (`store.PruneData`, `store.DeleteExpired`, `store.CollectBlobs`, `store.PruneAudit`, `store.PruneApprovals`, `store.PruneSeenKeys`, `store.AbandonTraces`, in batches of 500) and purges webhook dedup keys older than 24 h (hourly); `all` runs api, worker and scheduler in one process. The engine gets `COCON_PUBLIC_URL` for resume URLs. `serve` and `run` enable binary data with `COCON_BLOB_DIR` or `COCON_BLOB_S3_*` (an S3 bucket, checked at startup, plain HTTP client outside the network guard; [ADR 0038](../../decisions/0038-s3-blob-backend.md)) and output offload above `COCON_OFFLOAD_THRESHOLD` (`setupBlobs`; a warning when neither is set). `cocon run` stops when the execution waits durably (it has no scheduler to wake it). The `api` role also runs the `store.ExecutionEvents` listener that wakes webhook requests waiting for an answer, and passes `COCON_PUBLIC_URL` and the `COCON_WEBHOOK_*` settings as `api.WebhookConfig`. The registry holds the core nodes, the webhook trigger and Respond to Webhook nodes, the HTTP node (netguard client), the Postgres node (netguard dialer), the Code node, the LLM, email and [S3](nodes-s3.md) and [Microsoft Drive](nodes-drive.md) nodes, the [SFTP](nodes-sftp.md) and [IMAP](nodes-imap.md) nodes (netguard dialer), the [utility nodes](nodes-util.md), the built-in [declarative nodes](nodes-declarative.md) (Slack, Teams and Outlook, netguard client) and their credential types (including `webhookHmac`, `hmacSecret` and `slackApi`); the engine gets a credential vault (warning if `COCON_MASTER_KEY` is missing). Workers use `COCON_WORKER_LEASE` and the sweeper `COCON_SWEEP_INTERVAL`. The connection pool is sized to worker concurrency + 8 unless `COCON_DATABASE_MAX_CONNS` is set.
- `cocon migrate up|down|status` connects via `COCON_MIGRATION_DATABASE_URL`.
- `cocon validate [dir]` works offline: it compiles every file with the built-in registry (`newRegistry` with zero config) after `placeholders`, and fails on any error issue (including `test.pinned@1`). It also parses every fixture in `tests/<key>/<name>.json` and prepares its test copy (`testrun.NewCase`), so unknown nodes and unpinned side effects show up without a server. `loadRepo` refuses fixtures whose key has no workflow file. `cocon test [dir] [--key k] [-o json]` sends the workflows and fixtures to `POST /v1/projects/{id}/tests` (client timeout 30 minutes), prints PASS or FAIL per fixture with failures and the execution ID, and fails if any fixture failed. `cocon test --record <executionId> [--name n] [--key k]` instead fetches `GET /v1/executions/{id}/fixture` and writes `tests/<key>/<name>.json` (key from the workflow unless `--key`; it must be in the repository; an existing file is never overwritten). It prints the warnings and a reminder to review the real data before committing. `cocon plan|deploy [dir] [--publish] [-m] [--url] [--project] [-o text|json]` call `POST /v1/projects/{id}/deploy` (`plan` with `dryRun`). A 422 prints the plan's issues and fails. The manifest's activation requires `--publish`. `plan --detailed-exitcode` returns `ExitError{2}` when changes are pending; `cmd/cocon` exits with that code. A deploy that an approval policy holds (agent tokens, [ADR 0031](../../decisions/0031-approval-policies.md)) prints the approval and returns `ExitError{3}`. `cocon pull [dir] [--set-keys]` exports, sets suggested keys (`PUT …/key`), exports again, writes pretty JSON files and `cocon.json` (project, active workflows), and leaves other files alone.
- `cocon login <url> [--tenant] [--email] [--password-stdin | --token-stdin] [--token-name] [--expires never]` logs in (`POST /v1/auth/login`), creates a personal token (`POST /v1/me/tokens`), revokes the session (`POST /v1/auth/logout`), checks the token (`GET /v1/me`), stores it and revokes a replaced token of the same server. Without a terminal, tenant and email must be flags. `cocon logout` revokes the stored token (a 401/404 counts as revoked) and deletes the file.
- `cocon init [dir] [--project default]` writes a starter repository that `validate` and `test` pass.
- `cocon agent-token create --capability c [--project] [--name] [--expires 90d] [--workflow k] [--act-type t] [--act-credential n] [--client all|claude-code|cursor|vscode|windsurf|codex|generic|none] [-o json]` calls `POST /v1/projects/{id}/agent-tokens` (project from `--project` or `./cocon.json`); `list` and `revoke <id>` use the same resource.
- `cocon run <file|-> [-i JSON|@file|-] [--trigger id] [--tenant local] [--project local] [--timeout 10m] [-o json|text] [--items=true]`:
  - Validates and compiles the file first, with stand-in IDs for portable references; nothing is stored for an invalid workflow. Credential names and `key:` references are then resolved in the local project (`resolveLocal`).
  - Ensures the tenant (by slug) and project (by name), then a workflow whose ID is derived from tenant, project and workflow `name` (UUIDv5), so repeated runs share one workflow and its versions. The file is saved as a `draft_snapshot` version.
  - Runs an in-process worker restricted to that tenant (`WorkerConfig.TenantID`) with a 3 s lease, so cancellation takes effect within about a second. No sweeper runs.
  - Prints JSON (`RunResult`: execution, workflow, version, status, error, node runs with item counts and, unless `--items=false`, their output items with exact numbers) or a text table.
  - Exit code 0 only if the execution succeeded. Ctrl-C or `--timeout` cancels the execution and waits up to 30 s for it to settle.
- `cocon admin bootstrap --tenant <slug> --email <email> [--name] [--project default] [--password-stdin | --no-password] [--ttl 24h]` creates a tenant, its owner and a first project (the owner is its admin; `--project ""` for none) through `auth.BootstrapWith`, and prints the UI and MCP URLs (from `COCON_PUBLIC_URL`), a personal API token once, and the next commands (`cocon login`, `cocon init`, `cocon agent-token create`). The password is asked twice on a terminal, read from standard input with `--password-stdin`, or left unset with `--no-password`; without a terminal and without either flag the command refuses. Inputs are validated before anything is created; it fails if the tenant exists. The API (`serve`) gets `api.Deps` with the auth service, store, engine, credential vault and registry (`newEngine` returns engine, registry and vault).
- `serve` creates the process's [metrics](metrics.md), installs them as engine observer and API HTTP observer, and serves `GET /metrics` on `COCON_METRICS_ADDR` unless it is `off`; a listen error stops the process. `cocon run` has no metrics. `serve` also calls `tracing.Setup` (OTLP when `OTEL_EXPORTER_OTLP_ENDPOINT` is set), wraps the API handler in `otelhttp` and flushes spans on shutdown.
- `cocon healthcheck [url] [--timeout 3s]` exits 0 if `GET url` answers 2xx (default `http://127.0.0.1:8080/readyz`); container health checks use it because the image has no shell or curl.
- `cocon admin rotate-master-key` re-wraps every tenant key from `COCON_MASTER_KEY_PREVIOUS` to `COCON_MASTER_KEY` through `credential.Vault.RotateMasterKey` (per tenant, idempotent; [ADR 0048](../../decisions/0048-master-key-rotation.md)) and prints the counts; without a previous key it only checks that every tenant key is on the current one, and fails otherwise. `serve` gives the vault both keys (`masterKeys`, `Vault.WithPreviousMasterKey`) so credentials stay readable during the switch.
- `serve`, `run`, `admin bootstrap` and `admin rotate-master-key` call `store.CheckSchema` at startup and fail with "run `cocon migrate up`" when migrations are missing.
- Exit code 1 on any error; errors are printed once to stderr.

## Gotchas

- `serve` requires a reachable database at startup (fails fast).
- `cocon run` needs credentials created in its tenant to run nodes with credential slots; there is no CLI/API for creating them yet (step 10c).
- A `cocon serve` worker on the same database may also claim `cocon run`'s node runs (server workers claim all tenants); the result is the same.
- Command output goes to `cmd.OutOrStdout()` via `fmt.Fprint*`; golangci-lint's errcheck ignores these writes on purpose (`.golangci.yml`).
