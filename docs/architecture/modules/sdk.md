---
title: sdk package
status: current
summary: Public node SDK (pkg/sdk) — the Node interface, items, input/output, error classification, per-item helper and test doubles.
related_code:
  - pkg/sdk
---

# pkg/sdk

## Responsibility

The contract between the engine and node implementations ([engine design §7](../../ENGINE.md)).
Built-in nodes use it today; declarative nodes and WASM plugins will map onto
the same interface later (ADR 0010). It is the only public package: keep it
small and stable, and do not import `internal/` from it.
It is licensed Apache-2.0 (`pkg/sdk/LICENSE`) while the rest of the repo
is AGPL-3.0 (ADR 0017), so that boundary also keeps AGPL code out of nodes.

## Key files

Package `cocon.xebi.io/pkg/sdk`.

- `sdk.go` — `Item` (`JSON` + engine-managed `Lineage`), `Port`, `Kind`, `Description`, `Node`, `Input`, `Output`, `ExecutionInfo`.
- `errors.go` — `Retryable`, `Permanent`, `IsRetryable`.
- `peritem.go` — `PerItem`, `PerItemRoute` (route items unchanged to ports) and `ErrorItem`.
- `json.go` — `DecodeJSON` (numbers stay exact).
- `credential.go` — `CredentialType`/`CredentialField` (validation, secret values), `CredentialSlot`, `Credential` (`String`, `Decode`; never prints its data), `ErrNoCredential`.
- `sdktest/` — in-memory `Input`/`Output` for unit-testing nodes.

## Interfaces / contracts

- `Node.Execute(ctx, in, out)` must honour `ctx` (timeouts and cancellation arrive there) and must not keep references to items after returning.
- `Description` carries `RunAlways` (run even with no input items, e.g. Merge, Loop) and `Idempotent` (the sweeper may re-run it after a crash, ADR 0013).
- `Input.Param(name, itemIndex)` returns the parameter for item `itemIndex` of the first input port, with expressions evaluated ([ADR 0016](../../decisions/0016-expression-semantics.md)). `State()` is the node-private state written by the previous iteration (`Output.SetState`), used by Loop.
- `ParamValidator` (optional): `ValidateParams(params)` checks raw params at save time (e.g. Postgres: no expressions in SQL text).
- `DynamicOutputs` (optional): node types whose output ports depend on params (Switch) implement `OutputPorts(params)`; validation uses it instead of `Description.Outputs`.
- `Input.Credential(slot)` returns the decrypted credential assigned in the definition (`node.credentials`); `ErrNoCredential` if none. Slots and accepted types come from `Description.Credentials`.
- `Output.LoopDone()` is only meaningful for `KindLoop` nodes: it marks the final run, whose `done` items continue after the loop.
- **Errors:** explicit `Retryable`/`Permanent` wins; unclassified network timeouts are retryable, everything else permanent. Retries follow the node's `settings.retry`.
- `PerItem` loops over `main`, sets lineage, and applies `onError` per item (`continue` → error item on `main`, `errorOutput` → error item on port `error`, `stop` → the whole run fails).
- `ExecutionInfo.IdempotencyKey()` is `{execution}:{node}:{scope}`, stable across attempts.
- `ExecutionInfo` also carries `WorkflowID`, `Mode` and the workflow's `Vars` (read-only; the Code node passes them to user code).

## Gotchas

- Decode persisted JSON (e.g. `State()`) with `DecodeJSON`, not `json.Unmarshal`: the latter turns numbers inside `any` into float64 and corrupts IDs above 2^53.
- `sdktest.Input.ParamFunc` simulates per-item expression results; `sdktest` does not evaluate `{{ }}` itself.
- `ParamInto` decodes with exact numbers too (`DecodeJSON`); a plain `json.Unmarshal` there lost IDs above 2^53.
- `sdktest.Output` uses the field `Done` for the loop flag because a field named `LoopDone` would clash with the method.
