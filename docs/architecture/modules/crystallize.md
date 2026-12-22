---
title: crystallize module
status: current
summary: Turns the succeeded traces of an agent task into a linear workflow draft with fixtures and a report (ADR 0045 step 2) — grouping traces by shape, explaining each value as literal, input or reference, helper nodes that rebuild a step's input, and checking the draft against the recorded data.
related_code:
  - internal/crystallize
---

# crystallize

## Responsibility

Builds a workflow proposal from traces
([ADR 0045](../../decisions/0045-crystallization.md) step 2). The package is
pure: the [api](api.md) (`proposals.go`) loads the traces, names the
credentials, validates the draft like a dry-run deploy and answers. Nothing
is saved.

## Key files

Package `cocon.xebi.io/internal/crystallize`.

- `crystallize.go`: `Trace`, `Call`, `Propose`, `Proposal`, `Report`, `SuggestKey`, `FixtureName`; grouping by shape, why other shapes are not covered, and the fixtures.
- `builder.go`: the draft: one node per call, helper nodes for inputs (`feed`), and `verify`.
- `values.go`: `value` explains one value across the traces; sources, text templates, naming of inputs.
- `evidence.go`: `Recorded`, whether a fixture's pins are exactly what its trace recorded (ADR step 3).
- `crystallize_test.go`: a refund task end to end, varying item counts and inputs, uncovered traces. The API test is `TestProposeWorkflow` (`internal/api/proposals_integration_test.go`).

## Interfaces / contracts

- **Shape:** per call the node type, credential slots and names, parameter names, and the output ports a node chose (If, Switch). Failed and cancelled calls are left out first and reported as `ignoredCalls`. The largest group is used, among equals the one with the newest trace; it needs `MinTraces` (3), otherwise `Definition` is nil and the report says why.
- **Values**, in this order: equal in all traces → literal (the agent's own expressions stay as they are); equal to a field of the workflow's input or of an earlier step's output → reference (input first, then the nearest step, HTTP headers last); objects and arrays of the same form → field by field; texts → word by word (`/orders/{{ … }}/refund`), with at most two new inputs per text; otherwise → a new field of the workflow's input. Booleans and null never match a source, they agree too easily.
- **Unexplained:** a value that became an input after the first step, and any generated parameter that `verify` cannot reproduce.
- **Inputs of steps:** the first call's input is the workflow's input. Later calls get the previous node's items when these equal (or, for pinned nodes, contain) what the agent passed. Otherwise a Set node (`stepN-input`) builds the item, Split Out (`stepN-items`) a list, and Aggregate (`stepN-once`) makes a step run once after a node that emitted several items or none.
- **`verify`** evaluates every generated expression against each trace's data with the engine's expression rules. Fixtures cannot check this, because they pin the action nodes and with them their parameters.
- **Fixtures:** action nodes pinned with their outputs, other nodes and the last step expected to emit what they did, at most 1 MiB together (newest first), binary data left out with a warning.

## Gotchas

- Recorded data can contain `{{`; it is escaped before it goes into a parameter (`escape`).
- Which values vary decides everything: three traces with the same customer make the customer a literal. The report lists literals for that reason.
