---
title: Launch progress log
status: current
summary: Running log of the launch-readiness work — done, in flight, blocked on the maintainer, next — following the roadmap in reference/launch-readiness.md.
---

# Launch progress log

The plan and its reasons are in
[launch-readiness.md](../reference/launch-readiness.md). This log tracks
what happened against it. Newest first within each section.

## Done
- 2026-12-21: Fix: the chart's `helm test` pod retries (`restartPolicy: OnFailure`, 120 s deadline) instead of failing when Service endpoints lag behind ready pods (seen once in CI on #101).
- 2026-12-21: Milestone 4, step 1: node runs report `crashRecoveries` (how often another worker took a run over after its worker died) in the execution API, asserted by the chaos test; the demo uses it to show a recovery.
- 2026-12-21: Deployment defaults pinned to the release: `deploy/compose` and the Helm chart install `0.1.0` instead of `edge`, the systemd README installs the binary with `install.sh` instead of copying it from the image; `scripts/set-version.sh` sets (or `--check`s) all of them, and `release.yml` refuses a stable tag whose defaults differ ([releasing](../guides/releasing.md)). Maintainer confirmed `brew install` on macOS.
- 2026-12-21: First release v0.1.0 by the maintainer: `release` and `image` workflows green; GitHub release with six archives, checksums, SBOMs and `install.sh`; cask in `UemitCebi/homebrew-tap`; `ghcr.io/uemitcebi/cocon:0.1.0` (amd64, arm64). Checked from outside: `install.sh` installs v0.1.0 (checksum OK), `cosign verify-blob` on `checksums.txt` verifies. README fallback line removed.
- 2026-12-20: Milestone 3 closed: README Quick start is now server (pulled image) → CLI (brew or `install.sh`) → `login`/`init`/`test`/`deploy` → agent token; nothing is built from source. Milestone question answered in [launch-readiness §5, milestone 3](../reference/launch-readiness.md#milestone-3-client-tooling): **not yet** for the 60-second star — the first tag is missing (the install commands 404 until then) and the README has no demo; milestones 4–5 and the first release close that.
- 2026-12-20: Milestone 3, step 4: [agents guide](../guides/agents-mcp.md) section 2 rewritten: copy-paste MCP configurations for Claude Code (CLI and committed `.mcp.json`), Cursor, VS Code, Windsurf, Codex, generic Streamable HTTP clients and `mcp-remote` for stdio-only clients, token always from `COCON_AGENT_TOKEN` where the client can read the environment; a `curl` check of a token. Formats checked against each vendor's current docs on 2026-12-20.
- 2026-12-20: Milestone 3, step 3: GitHub Action (`action.yml` at the root, logic in `action/run.sh`): installs a release with `install.sh` and runs validate, test, plan (output `changes`) or deploy, with the output in the job summary; CI workflow `github-action` runs `examples/github-sync` through it (`uses: ./`) against a throwaway server (`test/action/start-server.sh`); [guide](../guides/github-action.md).
- 2026-12-20: Milestone 3, step 2: `cocon login <url>` / `logout` ([ADR 0051](../decisions/0051-cli-login.md): personal token named after the machine, session revoked at once, `cocon/config.json` mode 0600, env still wins, stored token only sent to its own server), `cocon init` (starter workflow + pinned fixture), `cocon agent-token create|list|revoke` printing MCP configs for Claude Code, Cursor, VS Code, Windsurf, Codex and generic clients; `admin bootstrap` now points at these commands instead of `curl`. Integration test covers login → init → test → deploy → agent token → MCP `initialize`.
- 2026-12-20: Milestone 3, step 1: CLI release ([ADR 0050](../decisions/0050-cli-release.md)): `.goreleaser.yaml` (linux/macOS/Windows × amd64/arm64, checksums, SBOMs, cosign keyless signature of `checksums.txt`, Homebrew cask for `UemitCebi/homebrew-tap`), `install.sh` (checksum always, signature when cosign is present), `release.yml` (tag `v*` only), CI job `release-snapshot` (full snapshot + `test/release/install-test.sh`), guides [installing the CLI](../guides/install-cli.md) and [releasing](../guides/releasing.md). Local snapshot: 53 s for all six archives. Maintainer approved the `SECURITY.md` response times (7 / 30 / 90 days).
- 2026-12-20: Milestone 2 closed: README status "experimental" → "pre-1.0", deployment in the feature table and roadmap, SECURITY.md linked. CI numbers on main: Compose install 27 s to a bootstrapped server (79 s with restore and key rotation), Helm on kind 16 s to a tested install (36 s total), systemd 1 s to ready (6 s total).
- 2026-12-20: Milestone 2, step 9: [operations guide](../guides/operations.md) (install comparison, hardening checklist, TLS, keys, backup/restore, upgrades, scaling, monitoring with a runbook per alert), troubleshooting guide, `deploy/monitoring` (Grafana dashboard, 9 Prometheus alerts with promtool unit tests; chart `metrics.prometheusRule`), CI job `monitoring`, `SECURITY.md` (private vulnerability reporting was already enabled). **Milestone 2 complete.**
- 2026-12-20: Milestone 2, step 8: `deploy/systemd` (sandboxed `cocon.service` as user `cocon`, `cocon-migrate.service` before every start; `systemd-analyze security` 1.2), CI job `systemd` (Debian 12 container booting systemd: install as the README says, run with the code node, restart, master key rotation).
- 2026-12-20: Milestone 2, step 7: Helm chart `deploy/helm/cocon` ([ADR 0049](../decisions/0049-helm-chart.md)): external Postgres, migration hook Job, one Secret (own or kept hook resource), S3 or RWX for blobs, HPA/PDB/Ingress/NetworkPolicy/ServiceMonitor; CI job `helm` (helm lint, ct lint, kubeconform, `test/helm/helm-test.sh` on kind: install, helm test, bootstrap, run, upgrade, master key rotation). First local run: 7 s to a tested install on kind, 27 s for everything.
- 2026-12-20: Milestone 2, step 6: master key rotation ([ADR 0048](../decisions/0048-master-key-rotation.md)): `COCON_MASTER_KEY_PREVIOUS`, `cocon admin rotate-master-key` (per tenant, idempotent), `deploy/compose/rotate-master-key.sh` (no downtime, two rolling restarts), rotation round trip added to the install test.
- 2026-12-20: Milestone 2, step 5: install test in CI (`install.yml`): bundle from scratch, bootstrap, CLI validate/test/deploy over HTTPS, a run, backup and restore, timings in the job summary. First local run: 20 s to a bootstrapped server, 46 s for everything; the CI job summary is the number to quote.
- 2026-12-20: Milestone 2, step 4: `deploy/compose/` production bundle (Caddy TLS, api/worker×2/scheduler, internal network for Postgres, read-only non-root containers, backups and `restore.sh`, `init.sh`). Checked by hand with `localhost`: `up` to all healthy in 22 s, bootstrap, login over HTTPS, backup → restore round trip. The CI job (step 5) makes this repeatable and measured.
- 2026-12-20: First image push done by the maintainer: `ghcr.io/uemitcebi/cocon:edge` (public, amd64 + arm64, cosign signature verified). Repository description and topics applied.
- 2026-12-20: Milestone 2, step 3: `cocon admin bootstrap` sets the owner password (terminal prompt or `--password-stdin`), creates a first project and prints the UI and MCP URLs; no more `curl` for the first login. (The role script with passwords from the environment shipped with ADR 0047.)
- 2026-12-20: [ADR 0047](../decisions/0047-rls-role-policies.md) implemented: no cocon role needs `BYPASSRLS`; roles created by a `CREATEROLE` admin from `deploy/postgres/roles.psql` with passwords from the environment; `cocon serve` refuses a role that bypasses RLS. Unblocks managed Postgres for Helm and one-click templates.
- 2026-12-20: Milestone 2, step 1: managed Postgres spike; today's `BYPASSRLS` roles fail on RDS, Aurora, Cloud SQL, AlloyDB, Aiven; proposed [ADR 0047](../decisions/0047-rls-role-policies.md).
- 2026-12-20: Milestone 2, step 2: multi-arch (amd64, arm64) image with SBOM, provenance and keyless cosign signing; CI builds and smoke-tests it on every change, pushes only for a tag or a manual run ([ADR 0046](../decisions/0046-release-artifacts.md)).
- 2026-12-20: Milestone 1: audit accepted with all five decisions (§7); D36 recorded in SPEC §14/§15; README status, feature table and roadmap brought up to date; [repository metadata](repo-metadata.md) drafted.
- 2026-12-19: Audit and roadmap drafted (`docs/reference/launch-readiness.md`).

## In flight
- Milestone 4, step 2: `examples/agent-demo/`.

## Blocked on the maintainer
- Nothing.

## Next
- Milestone 4: `examples/agent-demo/` (Compose bundle, seeded fake API, scripted agent session over MCP, approval in `/ui/`, a worker killed mid-run) and a VHS tape that generates the README GIF.
- Maintainer decision later: publish the chart to an OCI registry (`ghcr.io/uemitcebi/charts/cocon`) with the first release.
