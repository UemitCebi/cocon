---
title: 0027 Workflows as code
status: current
summary: Workflows live as JSON files in the engineer's repository (workflows/<key>.json plus an optional cocon.json manifest). Files use portable references — credentials by name, workflows by key — that the server resolves to IDs. One atomic server-side deploy endpoint compares content hashes, creates missing workflows, saves drafts, optionally publishes and sets activation, and doubles as plan (dry run); the CLI (validate, plan, deploy, pull) and later the MCP server use it. Postgres stays the source of truth; files are the source form.
---

# 0027. Workflows as code

- **Status:** accepted
- **Date:** 2026-12-13

## Context

[ADR 0026](0026-positioning.md) makes engineers and their agents the
primary users. Both work in repositories: they read, diff, review, test and
deploy files. Today a workflow exists only in the server. `cocon run` runs a
local file, but there is no way to keep a project's workflows in git and
deploy them reproducibly from CI.

What exists already makes this mostly a mapping problem:
- versions are content-addressed, so "did anything change?" is a hash
  comparison;
- drafts and publishing are separate, so deploys can stop at drafts;
- `CredentialRef` is an object, so a portable form can be added
  ([ADR 0022](0022-one-way-doors.md)).

SPEC §5.3 keeps Postgres as the source of truth, with Git as a sync target.
That stays. Files are the *source form* that engineers and agents edit, and
the server stores the *resolved form*.

## Decision

**Repository layout**
- `workflows/<key>.json` holds one workflow definition per file, in the
  existing format (schemaVersion 2). The **key** is the path below
  `workflows/` without `.json`, for example `billing/sync-invoices`. Keys
  match `^[a-z0-9][a-z0-9-]*(/[a-z0-9][a-z0-9-]*)*$` and are at most 200
  characters.
- `cocon.json` (optional) is the manifest:
  `{"project": "<project name>", "workflows": {"<key>": {"active": true}}}`.
  `active` is applied after publishing. A workflow not listed in the
  manifest keeps its activation.
- JSON only. It is the stored format, unambiguous, and agents write it
  well. YAML can be added later as another source syntax.

**Identity**
- Workflows get a nullable `key` column, unique per project. Deploying a
  key the first time creates the workflow; later deploys update it.
  Workflows created through the API have no key until `cocon pull`
  assigns one.
- Clients never choose workflow UUIDs. IDs are global primary keys, so a
  client-chosen ID could reveal that another tenant uses it.
- Renaming a file is a new key: plan shows a create, and the old workflow
  is reported as unmanaged. Deploy never deletes in v1.

**Portable references (source form)**
- Credentials: `{"name": "crm-prod"}` instead of `{"id": "…"}`. Names are
  unique per project already. They are resolved to IDs at deploy, so the
  same files deploy to different environments with different credentials.
- Workflows: in `settings.errorWorkflow` and in the `workflowId` parameter
  of `core.executeWorkflow@1`, `"key:billing/notify"` names a workflow of
  the same deploy or project. It is resolved to the UUID. Expressions are
  left alone.
- The stored definition contains IDs only, exactly as today. Version IDs
  hash the resolved form, so plan compares like with like. `pull` turns
  IDs back into names and keys where it can.

**One server-side deploy**
- `POST /v1/projects/{id}/deploy` takes
  `{workflows: [{key, definition}], publish, message, activation, dryRun}`
  and returns a plan with one entry per key:
  - `create`, `update`, `unchanged` for the draft;
  - `publish` or `unchanged` for the published version;
  - `activate` or `deactivate` for activation;
  - workflows of the project that have a key but are not in the request
    are listed as `unmanaged`.
- It resolves references, validates every workflow with the registry (the
  same issues as save and publish), and applies everything **in one tenant
  transaction**. Either the whole deploy lands or nothing does. Drafts are
  replaced regardless of revision: in this mode the files are
  authoritative, and the plan shows what is overwritten.
- `dryRun: true` is **plan**: everything except the commit.
- Permissions: `workflow:write` for drafts; `workflow:publish` in addition
  for `publish` and activation.
- The MCP server's author capability will call the same service (with
  publishing restricted by policy), so agents and CI share one path.

**CLI** (talks to the server API; `COCON_URL` and `COCON_TOKEN` come from
the environment and never from files)
- `cocon validate [dir]` works offline: it parses, upgrades, checks keys
  and in-repo `key:` references, and compiles with the built-in registry.
  It is suitable for pre-commit hooks and CI without a server.
- `cocon plan [dir]` is a server dry run, printed as a table or as JSON.
- `cocon deploy [dir] [--publish] [-m message]`. The exit code is 0 only
  if everything was applied.
- `cocon pull [dir]` writes the project's drafts as canonical, pretty JSON
  files, assigns keys (slugs of names) to workflows without one, and
  converts IDs to names and keys.
- `cocon run <file>` (local) also accepts the source form and resolves
  names in its local tenant.

## Consequences

- One code path for CI, the CLI and MCP agents. Plans are exact because
  they compare content hashes.
- Draft edits made in the server (later the UI) are overwritten by the next
  deploy of the same key. The plan makes this visible. A "files are
  authoritative" warning flag per workflow can come later if mixed editing
  becomes common.
- No deletion and no rename detection in v1. Unmanaged workflows are only
  reported.
- Credentials themselves are not deployed: secrets stay out of
  repositories. They are created per environment through the API.
- Test fixtures and dry *runs* are separate (the next slice-3 step). This
  ADR covers definitions only.

## Alternatives considered

- **Git as the primary store** (the server pulls from a repository):
  rejected in SPEC §5.3 for tenant isolation and transactional consistency.
  It may come later as a sync mode on top of this deploy endpoint.
- **Client-chosen workflow UUIDs in files:** simplest, but leaks existence
  across tenants and is hostile to humans. Rejected in favour of keys.
- **Client-side resolution and per-workflow API calls:** not atomic, and
  every client (CLI, MCP, CI plugins) would reimplement it. Rejected.
- **Credential names stored in versions** (resolved at run time): portable
  versions, but a rename would break live workflows, and version hashes
  would no longer pin the exact credential. Rejected.
