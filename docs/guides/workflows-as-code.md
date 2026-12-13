---
title: Workflows as code
status: current
summary: How to keep a project's workflows in a git repository and validate, plan, deploy and pull them with the cocon CLI, including CI usage.
related_code:
  - internal/cli
---

# Workflows as code

A project's workflows can live as files in your repository. You (or your
coding agent) edit them, review them in pull requests, and deploy them from
CI. The design is in [ADR 0027](../decisions/0027-workflows-as-code.md).

## Repository layout

```
cocon.json                     # optional manifest
workflows/
  billing/sync-invoices.json   # key "billing/sync-invoices"
  ops/alert.json               # key "ops/alert"
```

- Each file under `workflows/` holds one workflow definition (the [workflow format](../architecture/modules/workflow.md)). Its path without `.json` is the workflow's **key**. A key is made of lower-case letters, digits and dashes, with `/` separating folders. Renaming a file creates a new workflow.
- `cocon.json` looks like this:

  ```json
  {"project": "Billing", "workflows": {"billing/sync-invoices": {"active": true}}}
  ```

  `project` is the project name or ID on the server. `active` switches a workflow's triggers on or off after it is published.

## Portable references

Files should not contain server IDs, so they can deploy to any environment.

- **Credentials by name:** `"credentials": {"auth": {"name": "crm-prod"}}`. The credential must exist in the project; create it through the API. Secrets never go into the repository.
- **Workflows by key:** `"key:ops/alert"` in `settings.errorWorkflow` and in the Execute Sub-Workflow `workflowId` parameter. The key must be part of the same deploy or already exist in the project.

The server resolves these to IDs when it deploys. `cocon pull` turns IDs back into names and keys.

## Commands

The remote commands read the server from `COCON_URL` (or `--url`) and a personal API token from `COCON_TOKEN`. Use `-o json` for machine-readable output.

| Command | What it does |
|---|---|
| `cocon validate [dir]` | Offline: parses every file, checks keys and `key:` references within the repository, and compiles against the built-in node types. Needs no server; credential names are checked on deploy. |
| `cocon plan [dir] [--publish] [--detailed-exitcode]` | Server dry run: per workflow, `draft` is create, update or unchanged; `publish` and `activation` are shown when they apply. Lists project workflows that are not in the repository. With `--detailed-exitcode` it exits 2 when changes are pending. |
| `cocon deploy [dir] [--publish] [-m message]` | Applies everything **in one transaction**: new workflows, drafts, and with `--publish` new published versions and the activation from `cocon.json`. If the project changed since the server planned the deploy, or a workflow is invalid, nothing is applied. Workflows not in the repository are never deleted. |
| `cocon pull [dir] [--project name] [--set-keys=true]` | Writes the project's drafts to `workflows/<key>.json` and writes `cocon.json` with the project and the active workflows. Workflows without a key get one derived from their name. |
| `cocon run <file>` | Runs one file locally against the database (development). It also accepts names and keys, resolved in its local project. |

Permissions: `deploy` needs `workflow:write`, plus `workflow:publish` for `--publish` and activation.

## In CI

```sh
cocon validate .                      # every commit, no server needed
cocon plan . --publish --detailed-exitcode   # on pull requests: 2 = changes pending
cocon deploy . --publish -m "$GIT_SHA"       # on main
```

Deploys are idempotent. Redeploying the same files changes nothing, because versions are content-addressed.

## Gotchas

- Edits made on the server to a deployed workflow's draft are overwritten by the next deploy of its key. `plan` shows such workflows as `update`.
- `validate` cannot know which credential names exist. `plan` can.
- Activation in `cocon.json` requires `--publish`.
