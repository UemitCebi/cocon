---
title: Testing guide
status: current
summary: How to run and write tests, and what the CI expects to be green.
related_code:
  - go.mod
  - spikes/queue/go.mod
  - spikes/queue/setup_test.go
  - web/package.json
  - web/pnpm-lock.yaml
  - Taskfile.yml
  - scripts/go-coverage.sh
  - .github/workflows/ci.yml
  - .github/workflows/scorecard.yml
  - test/action/connectors.sh
  - .github/workflows/github-action.yml
  - examples/microsoft
  - examples/google
  - examples/services
  - test/install
  - .github/workflows/install.yml
  - .github/workflows/benchmarks.yml
  - test/helm
  - test/systemd
  - test/monitoring
  - .github/workflows/helm.yml
---

# Testing guide

## Connector workflow fixtures

The GitHub Action test job enables a temporary blob store and runs
`bash test/action/connectors.sh` after the GitHub sync trial. Use it only
on the disposable server from `test/action/start-server.sh` with
`COCON_BLOB_DIR` set before startup and its three output variables
exported. It creates disconnected credentials for name resolution,
validates the [Microsoft examples](../../examples/microsoft/README.md)
and the [Google](../../examples/google/README.md) and [service](../../examples/services/README.md) examples, then runs their pinned fixtures. No provider secrets are used.

## Running the tests

```bash
task test                 # all tests incl. integration (needs Docker), with -race; also the pkg/sdk module
task test:unit            # unit tests only (-short)
task coverage             # Go race and integration tests with statement coverage (needs Docker)
task test:chaos           # chaos tests: real processes killed/paused mid-run (needs Docker)
task test:install         # install deploy/compose from scratch, deploy, run, restore, rotate the master key; prints timings (Docker, ports 80/443)
task test:helm            # install deploy/helm/cocon on kind, deploy, run, upgrade, rotate; prints timings (Docker, kind, helm, kubectl)
task test:systemd         # install deploy/systemd on Debian 12 (container with systemd), deploy, run, restart, rotate (Docker)
task test:monitoring      # promtool rule tests, dashboard queries parse, Grafana loads the dashboard (Docker, jq)
task release:snapshot     # build the CLI release into dist/ (all platforms, checksums, cask; goreleaser)
task test:release         # install.sh installs from dist/ and refuses a wrong checksum
task test:golden:update   # regenerate golden workflow results, then review the diff
task bench                # engine benchmarks; compare with docs/reference/benchmarks.md
task bench:smoke          # CI correctness checks on one disposable stack
task bench:resilience     # worker loss, cross-tenant reads and contention on disposable Compose
task bench:launch         # HTTPS throughput and latency on fresh production Compose stacks (see benchmarks reference)
go test ./internal/store -run TestTenantIsolation -v   # a single test
(cd pkg/sdk && go test ./...)                         # the node SDK is its own module: ./... from the root skips it
```

## Go coverage

Run `task coverage` with Docker available. On every pull request and push
to main, the [CI](https://github.com/UemitCebi/cocon/actions/workflows/ci.yml)
test job runs the same script and writes the counts to its summary.
Download the `go-coverage` artifact or open `dist/coverage/` locally.
Start with `summary.md`, then open `root.html` or `sdk.html` for line
details. The corresponding `.out` profiles work with `go tool cover`
from each module's directory.

The README badge records a local baseline from 2026-12-23 at `0ab86e4`.

| Module | Covered | Statements | Coverage |
| --- | ---: | ---: | ---: |
| Root | 10,184 | 16,590 | 61.4% |
| SDK | 62 | 234 | 26.5% |
| Combined | 10,246 | 16,824 | 60.9% |

Each package measures its own tests with Go's atomic counters and
the race detector. We count all statements in both profiles, including
generated code, and divide total covered statements by total statements.
This excludes the web suite and separately tagged chaos tests. Coverage
has no minimum gate. To refresh the baseline, run the task on a clean
checkout and update this table, date, revision and
[badge](../assets/go-coverage.svg) together in a PR.

## OpenSSF Scorecard

On pushes to main and every Monday at 05:17 UTC, open the latest
[Scorecard run](https://github.com/UemitCebi/cocon/actions/workflows/scorecard.yml)
for the check scores. Download the `scorecard` artifact and inspect
`scorecard.json` for reasons and details. A successful job means the
report was produced. There is no score threshold.

The [Scorecard action](https://github.com/ossf/scorecard-action/blob/v2.6.0/README.md)
uses the read-only GitHub token. Some checks, including classic branch
protection, may lack visibility. Review inconclusive checks against the
repository settings. Reports stay in GitHub Actions with external
publication disabled.

## Dependency checks

Review the individual advisory IDs in the Scorecard artifact. Run
[govulncheck](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck)
with a patched Go toolchain and include the separate modules. From the
repository root, with Docker running, use:

```bash
go version
govulncheck -version
govulncheck -test ./...
(cd pkg/sdk && govulncheck -test ./...)
(cd spikes/queue && govulncheck -test ./... && go test ./...)
(cd spikes/sandbox && govulncheck ./...)
(cd web && pnpm install --frozen-lockfile && pnpm audit)
```

Compare production calls (`govulncheck ./...`) with test-only imports.
The queue experiment initializes disposable Postgres with the development
role scripts. Neither spike is linked into the server. Audit the full
frontend tree because the static bundle comes from development dependencies.
After updates, follow the [UI build and browser checks](development.md)
and verify the generated schema and embedded assets on a clean build.

## What CI enforces

The `benchmarks` workflow runs the equivalent of `task bench:smoke` on
pull requests and pushes to main. It checks all three workflow shapes,
worker loss, tenant boundaries and shared-worker contention on one stack.
A failed assertion or an execution timeout fails the job. Throughput and
latency have no pass thresholds.

For full results, select **Actions → benchmarks → Run workflow** and choose
a ref. The job runs the throughput and resilience suites sequentially.
The job summary shows the measurements. Download the `benchmarks-<sha>`
artifact for the JSON reports and Markdown summaries. A failed job may
retain partial JSON for diagnosis. See the [benchmark reference](../reference/benchmarks.md)
for workload settings and the published baseline.

`.github/workflows/ci.yml` on every PR: `go vet`, `go test -race` (incl.
integration tests), `go build`, the CLI release as a snapshot with an `install.sh` test (job `release-snapshot`, [ADR 0050](../decisions/0050-cli-release.md)), the chaos tests (separate job), golangci-lint, `sqlc diff` (generated code is
current). `.github/workflows/image.yml` builds and smoke-tests the image for
amd64 and arm64. `.github/workflows/demo.yml` runs the [agent demo](../../examples/agent-demo/README.md) (`demo.sh --yes` and `crystallize.sh --yes`, image built from the commit), whose every printed claim is a check. `.github/workflows/github-action.yml` runs the [GitHub Action](github-action.md) (`uses: ./`) on `examples/github-sync` against a throwaway server (`test/action/start-server.sh`). `.github/workflows/install.yml` runs the install test
(`test/install/install-test.sh`): on a clean runner it installs
`deploy/compose` as an operator would (`init.sh`, `docker compose up`,
`admin bootstrap`), checks HTTPS, login, the MCP endpoint and that only
Caddy publishes ports, validates, tests, deploys and runs
`test/install/repo` with the CLI over HTTPS, then backs up, restores and
checks the run survived, and finally rotates the master key with
`rotate-master-key.sh` and checks a credential still opens. It writes the timings to the job summary; every
install time cocon publishes comes from there. `.github/workflows/helm.yml`
lints the chart (`helm lint --strict`, `ct lint`, kubeconform for every
`ci/*-values.yaml`) and runs `test/helm/helm-test.sh`: a fresh kind cluster,
Postgres prepared with `deploy/postgres/roles.psql`, `helm install --wait`,
`helm test`, bootstrap, `cocon deploy` and a run, `helm upgrade` (migration
hook again, more workers) and a master key rotation through the chart's
values. The script uses its own kubeconfig. The `systemd` job in
`install.yml` runs `test/systemd/systemd-test.sh`: the units from
`deploy/systemd` on a Debian 12 container booting systemd, installed as the
README says, then bootstrap, a run (with the code node under the unit's
sandboxing), a restart that migrates again, a master key rotation, and the
`systemd-analyze security` score in the summary.
`.github/workflows/monitoring.yml` runs `test/monitoring/check.sh`:
`promtool check rules` and the rule unit tests in
`test/monitoring/cocon-rules.test.yaml` (add a case with every new alert),
every PromQL query of the Grafana dashboard parsed by promtool, the
dashboard loaded into a throwaway Grafana, and the Helm chart's copy of the
rules compared with `deploy/monitoring/cocon-rules.yaml`.
`.github/workflows/maat.yml`
runs `maat check`.

## Writing tests

- Tests live next to the code (`*_test.go`); table-driven where it fits.
- **Integration tests** use [testcontainers-go](https://golang.testcontainers.org)
  with `postgres:18-alpine`, apply the real migrations and connect as
  `cocon_app`, exactly like production. They skip under `-short` or without Docker.
- **API end-to-end test** (`internal/api/e2e_integration_test.go`): the slice 1
  reference workflow over HTTP, with a real HTTP service and a target Postgres
  database in the same container. Extend it when a slice adds a user-visible path.
- **Golden workflow tests** (`internal/engine/runner/golden_test.go`): each
  `testdata/golden/<name>.workflow.json` runs with `<name>.input.json` on real
  workers; status, errors and outputs of every node run must equal
  `<name>.golden.json`. Add a case for every engine or node behaviour worth
  pinning; regenerate with `task test:golden:update` and review the diff.
- **Chaos tests** (`test/chaos`, build tag `chaos`): build the binary, run
  `cocon serve --role=worker|scheduler` processes with a 1.5 s lease against a
  test database and SIGKILL/SIGSTOP them mid-run — an idempotent node is
  finished by another worker, a non-idempotent one becomes `interrupted` and is
  retried by the user, a paused worker's late result is fenced off, and Merge
  runs exactly once under concurrent commits and crashes.
- **Tenant isolation is tested, not assumed:** every new tenant-scoped table
  gets a cross-tenant test like `internal/store/store_test.go`
  ([ADR 0004](../decisions/0004-multi-tenancy-rls.md)).
