---
title: testrun module
status: current
summary: Workflow test fixtures (ADR 0028) — the fixture format, the test.pinned@1 stand-in node, test copies with pinned nodes and the side-effect rule, assertions, the runner that executes fixtures as mode "test" executions of hidden scratch workflows, and recording fixtures from executions.
related_code:
  - internal/testrun
---

# testrun

## Responsibility

Runs workflow tests ([ADR 0028](../../decisions/0028-test-fixtures.md)).
A fixture gives trigger input, pins node outputs and asserts on the result.
The [api](api.md) endpoint `POST /v1/projects/{id}/tests` resolves the
workflows like a deploy ([deploy](deploy.md)) and runs each fixture with
this package. `cocon validate` and `cocon test` ([cli](cli.md)) use it too.

## Key files

Package `cocon.xebi.io/internal/testrun`.

- `fixture.go`: `Fixture`, `Expect`, `NodeExpect` (custom JSON: `ran`, `error`, any other key is a port), `PortExpect`, `ParseFixture` (strict, exact numbers; checks `state` with `wfstate.Check`, `$binary` in pins and expectations, at most `MaxPinnedBinary` pinned bytes, no `$binary` in `input`), `RunTimeout`. `Fixture.State` is the workflow state snapshot the run reads, `Expect.State` the keys it must save ([ADR 0032](../../decisions/0032-sync-primitives.md)).
- `pinned.go`: the `Pinned` node type (`test.pinned@1`) and `RejectPinned`.
- `binary.go`: binary data in fixtures ([ADR 0042](../../decisions/0042-binary-data-in-fixtures.md)): `BinaryKey` (`$binary`), `BinarySpec`, `MaxPinnedBinary`, validation for `ParseFixture`, and `matchBinary` for `Check`.
- `prepare.go`: `Prepare` builds the test copy; `HasSideEffects`.
- `assert.go`: `Observed`, `Check`, `Failure`.
- `runner.go`: `Case`/`NewCase` (prepare and compile), `Runner.Run`, `Result`.
- `record.go`: `Record` (loads an execution), `LoadRuns` (its node runs with outputs, also used for proposals) and `RecordRuns` (pure), `Recording`, `ErrNotRecordable`.
- `testrun_test.go`: parsing, preparation and the side-effect rule, assertions. The end-to-end path is tested in the api (`TestRunTests`) and cli (`TestTestCommand`).

## Interfaces / contracts

- **`test.pinned@1`** has one input (`main`) and the output ports listed in its `ports` param (`sdk.DynamicOutputs`). The items are in `data`, base64 of the JSON `port → items`, so pinned strings that contain `{{` are never evaluated as expressions. Every run emits the same items. A pinned item's `$binary` entries are stored through `sdk.PutBlob` on every run (content-addressed, so repeats cost nothing) and become the item's binary data; the engine needs a blob store.
- **`Prepare(def, fixture, registry)`** works on a clone of a resolved definition:
  - Pinned, live, expected and trigger node IDs must exist; a node cannot be both pinned and live.
  - A pinned node keeps its ID, name and connections. Its type becomes `test.pinned@1` with the original's output ports (`OutputsFor` for dynamic ports), its credentials are dropped, and `retry` and `timeout` are reset. `onError: errorOutput` stays so that error connections remain valid. `alwaysRun` is kept, and set when the original type runs always (Merge, Aggregate). Connections into it go to `main` (duplicates removed).
  - Triggers and Loop nodes cannot be pinned.
  - Nodes with side effects (`HasSideEffects`: category `action`, `core.executeWorkflow`, `core.approval`) must be pinned or in `live`; all offenders are listed in one error. For agent tokens the API also limits `live` to workflows they could run without a person ([ADR 0031](../../decisions/0031-approval-policies.md)).
  - The copy drops `settings.errorWorkflow` and saves all data (`saveData: all`).
  - `Prepared.UsesCredentials` is true when a node of the copy still has credentials; the API then requires `credential:use`.
- **`Check(expect, observed)`**: the execution status (default `succeeded`); per node `ran` (any run that was not skipped), `error` (substring of any failed run's message), and per port `count` or `items`. Outputs are concatenated over all runs of the node in run order. `items` with `match: exact` compares equal lists; `subset` needs the same length and every expected top-level field equal. Numbers compare by exact value (`1.0` equals `1`). Observed items carry their binary data as `$binary` (name → `{id, size, fileName, mimeType}`); it is compared only when the expected item has `$binary`: names must match (exact) or be present (subset), and per name the given `fileName`, `mimeType`, `size`, and content (`text`/`base64`, hashed and compared with the content-addressed ID). `expect.state` is a subset match against the state the run would save (`executions.state_after`, else its snapshot); test executions never save state. Failures are sorted by node and port.
- **`Runner.Run`**:
  1. `store.ScratchWorkflow` gets or creates the key's hidden workflow (`workflows.test_of`).
  2. The test copy is saved as a draft snapshot version.
  3. `engine.Start` with mode `test`.
  4. It polls until the execution is neither `running` nor `waiting` (the server's scheduler wakes durable waits), bounded by the fixture timeout.
  5. On timeout the execution is cancelled and the result reports `timed out after …`.
  6. Node runs and their output items are collected and checked.

  Workers run the executions; the runner only starts and waits.
- **`Record(ctx, store, registry, tenant, execution)`** makes a fixture from a finished execution:
  - Refused with `ErrNotRecordable`: test runs, executions that are not `succeeded` or `failed`, pruned data, outputs that were not saved (`saveData`), unknown node types, no trigger run or several.
  - The trigger that ran becomes `trigger`; its `main` items become `input` (the engine stores the start input as the trigger's output).
  - Nodes with side effects are pinned with the outputs of their first run that was not skipped (the `error` port left out), or with nothing if they did not run, and get a `ran` expectation.
  - Every other node gets `ran: false` if it did not run; otherwise its first error, and per port its items (exact) or `count: 0`.
  - `expect.status` is the execution's status.
  - Warnings name what a replay cannot reproduce: a side-effect node that ran several times (pinned items repeat every run) or failed (pinned nodes never fail), and binary data (left out).

## Gotchas

- Only nodes are pinned, never HTTP traffic: a new connector is safe in tests only if its category is `action`.
- A pinned node inside a loop body emits its items on every iteration.
- Recorded expectations are exact. Fields that change on every run (timestamps, random IDs) need editing: drop them and use `"match": "subset"`, or assert `count` only.
- `test.pinned@1` must be registered wherever fixtures run (`cocon serve`'s registry has it). Validation outside tests (`issuesOf`, `cocon validate`) rejects it through `RejectPinned`.
- Scratch workflows are filtered out of workflow listings, exports and deploys by `test_of IS NULL`. Their executions never start error workflows (`QueueErrorTrigger` skips mode `test`).
