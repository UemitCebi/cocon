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
tests/
  billing/sync-invoices/
    new-invoice.json           # a fixture of "billing/sync-invoices"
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

Install the CLI first ([installing the CLI](install-cli.md)), then log in and start a repository:

```sh
cocon login https://cocon.example.com     # asks for tenant, email, password; stores a personal token
cocon init my-automations && cd my-automations
cocon validate && cocon test && cocon deploy
```

`cocon login` stores a personal API token named after your machine in the user config directory (`cocon/config.json`, mode 0600; [ADR 0051](../decisions/0051-cli-login.md)); `cocon logout` revokes it. `--url`/`COCON_URL` and `COCON_TOKEN` take precedence, which is what CI uses; the stored token is only sent to the server it belongs to. `cocon init` writes `cocon.json` (project `default`, the one `admin bootstrap` creates; change it with `--project`), a starter workflow and a fixture that pins its HTTP request. Use `-o json` for machine-readable output.

| Command | What it does |
|---|---|
| `cocon validate [dir]` | Offline: parses every file, checks keys and `key:` references within the repository, and compiles against the built-in node types (including `llm.prompt@1`, `email.send@1`, `s3.object@1`, `sftp.file@1` and `imap.read@1`, which fixtures must pin). Needs no server; credential names are checked on deploy. |
| `cocon plan [dir] [--publish] [--detailed-exitcode]` | Server dry run: per workflow, `draft` is create, update or unchanged; `publish` and `activation` are shown when they apply. Lists project workflows that are not in the repository. With `--detailed-exitcode` it exits 2 when changes are pending. |
| `cocon deploy [dir] [--publish] [-m message]` | Applies everything **in one transaction**: new workflows, drafts, and with `--publish` new published versions and the activation from `cocon.json`. If the project changed since the server planned the deploy, or a workflow is invalid, nothing is applied. Workflows not in the repository are never deleted. With an agent token (`cca_…`) under a deploy [approval policy](agents-mcp.md#4-require-approval-for-some-actions), a deploy that changes existing workflows waits for a person: it prints the approval and exits 3. |
| `cocon pull [dir] [--project name] [--set-keys=true]` | Writes the project's drafts to `workflows/<key>.json` and writes `cocon.json` with the project and the active workflows. Workflows without a key get one derived from their name. |
| `cocon test [dir] [--key k]` | Runs every fixture in `tests/` on the server against the workflow files as they are, without deploying them. Prints PASS or FAIL per fixture and exits 1 if any failed. `--record <executionId> --name n` writes a fixture from a past execution instead. See [Testing](#testing). |
| `cocon run <file>` | Runs one file locally against the database (development). It also accepts names and keys, resolved in its local project. Binary data uses the same blob store settings as `serve` (`COCON_BLOB_DIR` or `COCON_BLOB_S3_*`). |

Permissions: `deploy` needs `workflow:write`, plus `workflow:publish` for `--publish` and activation. `test` needs `workflow:write`, plus `credential:use` when nodes that run for real have credentials.

## Testing

A fixture is a test of one workflow: `tests/<key>/<name>.json` ([ADR 0028](../decisions/0028-test-fixtures.md)).

```json
{
  "description": "new leads are tagged",
  "input": {"source": "crm"},
  "pin": {"fetch": {"main": [{"id": 1, "status": "new"}, {"id": 2, "status": "old"}]}},
  "expect": {
    "nodes": {
      "tag": {"main": {"items": [{"id": 1, "tagged": true}], "match": "subset"}},
      "notify": {"ran": false}
    }
  }
}
```

- `input` is the trigger's items (an object or an array). `trigger` picks the trigger node when the workflow has several.
- `pin` replaces a node by fixed output items per port: the node does not run. Pin nodes that call other systems.
- Files: a pinned item's `"$binary": {"data": {"text": "id,amount\n1,9.50\n", "fileName": "a.csv", "mimeType": "text/csv"}}` becomes its binary data (`base64` instead of `text` for other files; at most 1 MiB per fixture). Pin the node that fetches the file and let the parsing nodes run. An expected item with `$binary` checks the node's files by any of `text`/`base64`, `fileName`, `mimeType` and `size`.
- **Safe by default:** nodes that can reach other systems (HTTP, Postgres, Slack and other `action` nodes, sub-workflows, approvals) must be pinned or listed in `"live": ["node-id"]`. Otherwise the fixture is refused before anything runs. Code, transform and flow nodes always run for real.
- `expect.status` is `succeeded` (default) or `failed`. Per node: `ran` (true or false), `error` (a substring of the node's error), and per output port `count` or `items`. `items` must match exactly (`"match": "exact"`, the default), or with `"match": "subset"` each item needs only the fields you list. Numbers compare by value.
- `timeout` bounds the run (default `60s`, at most `5m`).
- Test runs never save workflow state or seen keys, and `core.dedupe@1` sees no keys from live runs, so a fixture gives the same result however often the workflow ran ([ADR 0040](../decisions/0040-deduplication.md)).

`cocon validate` checks fixtures offline: their format, the node IDs they name, and the side-effect rule. `cocon test` runs them on the server:

```
PASS  billing/sync-invoices/new-invoice (84ms)
FAIL  billing/sync-invoices/duplicate (91ms)
      tag.main: item 0 is {"id":2,"tagged":false}, want {"id":2,"tagged":true}
      execution 01939d2e-…

1 passed, 1 failed
```

### Recording a fixture

Instead of writing a fixture by hand, record one from an execution:

```sh
cocon test . --record 01939d2e-… --name new-invoice
```

This writes `tests/<key>/new-invoice.json`:
- the run's trigger items become `input`;
- nodes with side effects are pinned with what they emitted;
- every other node is expected to emit exactly what it emitted.

The command prints warnings for what a replay cannot reproduce, for example a pinned node that failed or ran in a loop.

**Review the file before you commit it.** It holds the execution's real data. Replace personal data and secrets with placeholders, both in `input` and `pin` and in the expectations. Fields that change on every run (timestamps, generated IDs) need editing too: remove them and use `"match": "subset"`.

### Where tests run

Each fixture runs as an execution with mode `test` in a hidden scratch workflow of its key. Real workflows, their versions and their execution history stay untouched; the failed execution can be inspected through the API.

## In CI

```sh
cocon validate .                      # every commit, no server needed
cocon test .                          # on pull requests: fixtures on a test server
cocon plan . --publish --detailed-exitcode   # on pull requests: 2 = changes pending
cocon deploy . --publish -m "$GIT_SHA"       # on main
```

Deploys are idempotent. Redeploying the same files changes nothing, because versions are content-addressed.

On GitHub, the [cocon GitHub Action](github-action.md) does the same in four steps without installing anything by hand.

## Gotchas

- Edits made on the server to a deployed workflow's draft are overwritten by the next deploy of its key. `plan` shows such workflows as `update`.
- `validate` cannot know which credential names exist. `plan` can.
- Activation in `cocon.json` requires `--publish`.
- A pinned node emits its items every time it runs, also on every iteration of a loop.
- Fixtures compare binary data only where an expected item has `$binary` ([ADR 0042](../decisions/0042-binary-data-in-fixtures.md)).
- Coding agents connected through MCP get this layout, the definition and fixture formats and the expression rules from the `get_authoring_guide` tool ([agents guide](agents-mcp.md)). Keep the two in step when the formats change.
