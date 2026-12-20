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
- 2026-12-20: Milestone 2, step 3: `cocon admin bootstrap` sets the owner password (terminal prompt or `--password-stdin`), creates a first project and prints the UI and MCP URLs; no more `curl` for the first login. (The role script with passwords from the environment shipped with ADR 0047.)
- 2026-12-20: [ADR 0047](../decisions/0047-rls-role-policies.md) implemented: no cocon role needs `BYPASSRLS`; roles created by a `CREATEROLE` admin from `deploy/postgres/roles.psql` with passwords from the environment; `cocon serve` refuses a role that bypasses RLS. Unblocks managed Postgres for Helm and one-click templates.
- 2026-12-20: Milestone 2, step 1: managed Postgres spike; today's `BYPASSRLS` roles fail on RDS, Aurora, Cloud SQL, AlloyDB, Aiven; proposed [ADR 0047](../decisions/0047-rls-role-policies.md).
- 2026-12-20: Milestone 2, step 2: multi-arch (amd64, arm64) image with SBOM, provenance and keyless cosign signing; CI builds and smoke-tests it on every change, pushes only for a tag or a manual run ([ADR 0046](../decisions/0046-release-artifacts.md)).
- 2026-12-20: Milestone 1: audit accepted with all five decisions (§7); D36 recorded in SPEC §14/§15; README status, feature table and roadmap brought up to date; [repository metadata](repo-metadata.md) drafted.
- 2026-12-19: Audit and roadmap drafted (`docs/reference/launch-readiness.md`).

## In flight
- Milestone 2, step 4: `deploy/compose/` production bundle (Caddy TLS, separate api/worker/scheduler, backups, `init.sh`).

## Blocked on the maintainer
- First push of the image to `ghcr.io/uemitcebi/cocon`: run the `image` workflow manually with `push` enabled (or push a `v*` tag). Afterwards set the package visibility to public in the package settings.
- Apply the [repository metadata](repo-metadata.md) (description, topics; optionally Discussions and private vulnerability reporting).

## Next
