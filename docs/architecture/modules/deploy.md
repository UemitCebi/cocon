---
title: deploy module
status: current
summary: Workflows as code (ADR 0027) — workflow keys, portable references (credentials by name, workflows by "key:"), resolving and exporting them, and planning a deploy against a project's current state.
related_code:
  - internal/deploy
---

# deploy

## Responsibility

Plans deploys of workflows from files ([ADR 0027](../../decisions/0027-workflows-as-code.md)).
The package is pure: it does no IO. The [api](api.md) loads the project's
state from the [store](store.md), calls `MakePlan`, and lets the store apply
the plan in one transaction. The CLI, and later the MCP server, use it
through the API.

## Key files

Package `cocon.xebi.io/internal/deploy`.

- `deploy.go`:
  - keys: `ValidKey`, `SuggestKey`;
  - references: `Refs`, `Resolve`, `Portable`;
  - deploys: `Request`/`Item`, `Current`, `MakePlan`, `Plan`/`Entry` and the action constants.
- `deploy_test.go`: keys, the resolve and export round trip, and plans (create, unchanged, rename, activation, invalid input, bad requests).

## Interfaces / contracts

- **Keys** match `^[a-z0-9][a-z0-9-]*(/[a-z0-9][a-z0-9-]*)*$` and are at most 200 characters. A key is the file path below `workflows/` without `.json`. `SuggestKey` slugs a name, so "Sync new leads" becomes `sync-new-leads`.
- **Source form** (files). Two kinds of reference are portable:
  - A node credential may be `{"name": "<credential name>"}` instead of `{"id": …}`. Giving both is an issue.
  - `"key:<key>"` may appear in `settings.errorWorkflow` and in the `workflowId` parameter of `core.executeWorkflow@1`. Expressions are left alone.

  `Resolve` rewrites both to IDs. Unknown names and keys become error issues. `Portable` is the inverse and leaves unknown IDs as they are.
- **`MakePlan(req, current, credentials, compile)`:**
  - Request errors (`ErrBadRequest`) are:
    - no workflows, or more than 500;
    - an invalid or duplicate key;
    - activation of a key that is not in the deploy.
  - New keys get a workflow ID (UUIDv7) before resolving, so references between new workflows work.
  - Each definition is parsed, resolved and compiled. Any error issue makes the plan invalid (`Valid` false).
  - Each `Entry` records actions:
    - `draft`: `create`, `update` or `unchanged`. Drafts are compared as canonical JSON, so name and ui count.
    - `publish` (with `publish`): `publish` or `unchanged`, by comparing the version ID with the live version.
    - `activation` (when the key is named): `activate`, `deactivate` or `unchanged`. Activating a workflow that has no live version after the deploy is an issue.
  - `Unmanaged` lists the project's keys that are not in the deploy. A deploy never deletes them.
  - The entry also carries the resolved `Def`, `BaseRevision`, `WasPublished` and `WasActive`. The store checks these when applying.
- `Request.NeedsPublish()`: publishing and activation need `workflow:publish`.

## Gotchas

- Only `core.executeWorkflow@1`'s `workflowId` is treated as a workflow reference (`workflowRefParams`). A new node type with a workflow ID parameter must be added there.
- Stored definitions never contain names or `key:` references. Validation rejects name-only credential references ([workflow](workflow.md)).
