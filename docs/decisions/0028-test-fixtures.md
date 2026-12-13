---
title: 0028 Test fixtures
status: current
summary: Workflows are tested with fixture files (tests/<key>/<name>.json) that give trigger input, pin node outputs and assert on node outputs and the execution status. Pinned nodes are replaced by an internal test.pinned@1 node with the original's output ports; nodes with side effects (category action, sub-workflows, approvals) must be pinned or explicitly marked live. The server runs fixtures as mode "test" executions of hidden per-key scratch workflows; cocon test and MCP agents use the same endpoint. Recording fixtures from real executions follows.
---

# 0028. Test fixtures

- **Status:** accepted
- **Date:** 2026-12-13

## Context

[ADR 0026](0026-positioning.md) needs every workflow change, whether an
engineer or an agent writes it, to show that it works before a person
approves it. [ADR 0027](0027-workflows-as-code.md) put workflows in
repositories. What is missing is tests that run in CI and that agents can
call through MCP.

Workflows talk to real systems, so tests must be safe by default: a test
must never post to Slack or write to a production database by accident.

## Decision

**Fixture files**: `tests/<key>/<name>.json` belongs to the workflow
`workflows/<key>.json`.

```json
{
  "description": "new leads are tagged",
  "trigger": "t",
  "input": [{"id": 1, "status": "new"}],
  "pin": { "fetch": {"main": [{"id": 1, "email": "a@example.com"}]} },
  "live": [],
  "expect": {
    "status": "succeeded",
    "nodes": {
      "tag": { "main": { "items": [{"id": 1, "tagged": true}], "match": "subset" } },
      "notify": { "ran": false }
    }
  }
}
```

- `trigger` names the trigger node to start at. It is optional when the
  workflow has one trigger. `input` is the trigger's items (an object or an
  array of objects).
- `pin` maps a node ID to its output items per port. A pinned node is not
  executed.
- `live` lists node IDs that may run for real although they have side
  effects (see below).
- `expect`:
  - `status` is `succeeded` (the default) or `failed`.
  - `nodes` holds, per node ID:
    - `ran` (bool);
    - `error` (a substring of the node's error);
    - per port, either `count` or `items`.
  - `items` compares JSON with exact numbers. `match` decides how:
    - `exact` (the default): equal lists;
    - `subset`: same length, and every expected object's fields are present
      with equal values.
  - Binary data is not compared in v1.

**Pinning replaces nodes in a test copy.** Before the run, each pinned node
becomes `test.pinned@1`. That node emits the pinned items, declares the
original type's output ports (so connections stay valid) and keeps the
node's ID, name and connections. The workflow under test is otherwise
unchanged. Pinning nodes rather than HTTP traffic covers every node type the
same way, including future connectors. Triggers cannot be pinned; `input`
feeds them.

**Safe by default.** Some nodes can have side effects:
- category `action` (HTTP, Postgres, declarative nodes such as Slack);
- `core.executeWorkflow` (starts real executions);
- `core.approval` (waits for a person).

Such a node must be pinned or listed in `live`; otherwise the test is
rejected before anything runs. Code, transform and flow nodes run for real,
because they are pure: the Code node has no network.

**Where tests run.** On the server, through one endpoint:
`POST /v1/projects/{id}/tests`.
- The request carries `{workflows: [{key, definition}], fixtures: [{key,
  name, fixture}]}`.
- Definitions are in source form and resolved like a deploy, so tests can
  run before a deploy, for example on a pull request.
- The response has per-fixture results: pass or fail, the failed
  assertions, and the execution ID for inspection.
- Each fixture runs as an execution with mode `test` (a new mode) of a
  **scratch workflow**: a hidden workflow per project and key
  (`workflows.test_of = key`).
  - Scratch workflows are never listed, exported, deployed or activated.
  - Their executions never start error workflows.
  - Retention cleans them up like other executions.
  - Real workflows' version history and executions stay untouched.
- Permissions are `workflow:write`, plus `credential:use` when a fixture has
  `live` nodes.
- Each fixture has a timeout (60 s by default, at most 5 min). Fixtures run
  in parallel on the workers.

**CLI.** `cocon test [dir] [--key k] [-o json]` sends the repository's
workflows and fixtures and prints PASS or FAIL per fixture. Its exit code is
1 on any failure. The MCP author capability will call the same endpoint.

**Recording, as a second step.** `cocon test --record <executionId> --name
n` turns a past execution into a fixture:
- the trigger input comes from the run;
- side-effect nodes are pinned with their recorded outputs;
- every other node gets an expectation from its actual output.

This is also the first building block for crystallization (SPEC §10.3):
observed runs become checked, repeatable artifacts.

**Implementation notes** (recorded after the decision):
- Recording is a server operation, `GET /v1/executions/{id}/fixture`
  (`execution:read`), so MCP agents can use it too. It answers with
  warnings for what a replay cannot reproduce: a pinned node that failed or
  ran more than once, and binary data. Test runs are not recordable.
- `credential:use` is required whenever a node of the test copy keeps
  credentials, not only for `live` nodes. A non-action node with a
  credential (for example HMAC signing) would otherwise use a secret
  without the permission.
- Recorded fixtures hold real execution data. The CLI reminds the user
  to replace personal data and secrets with placeholders before committing.

## Consequences

- A workflow change can be tested before it is deployed, by CI or by an
  agent, without touching real systems unless a fixture says so
  explicitly.
- Tests need a server (and therefore Postgres), as `cocon plan` does. A
  local `cocon serve` from Compose is enough for development.
- `test.pinned@1` is registered in every registry. It could appear in a
  hand-written workflow; validation rejects it outside test runs.
- The side-effect rule depends on node categories. New node types must use
  `action` for anything that leaves the process.

## Alternatives considered

- **Mocking HTTP traffic** (recorded cassettes): this covers only HTTP
  nodes, is brittle against request details, and does nothing for Postgres,
  SFTP or SMTP. Rejected.
- **Running tests against the real workflow** (its versions and execution
  list): test noise would mix with production history, and new workflows
  would have to be deployed first. Rejected in favour of scratch
  workflows.
- **A local in-memory engine:** the engine is built on Postgres. A second
  execution path would drift from the real one. Rejected.
