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
It is its own Go module (`pkg/sdk/go.mod`, `go 1.24`, standard library only;
[ADR 0022](../../decisions/0022-one-way-doors.md)): third parties do not pull in
the engine, and `internal/` imports are impossible. The root module uses it via
`replace cocon.xebi.io/pkg/sdk => ./pkg/sdk`; `task test`/`task lint` and CI run
it separately (`./...` from the root does not include it).

## Key files

Package `cocon.xebi.io/pkg/sdk`.

- `sdk.go` — package doc (value domain, stability policy), `Item` (`JSON` + engine-managed `Lineage`), `Port`, `Kind`, `Mode`, `Description`, `Node`, `Input`, `Output`, `ExecutionInfo`.
- `values.go` — `Value` (Go value → value domain), `Int64`, `Float64`.
- `errors.go` — `Retryable`, `Permanent`, `IsRetryable`, `WithCode`, `ErrorCode`.
- `binary.go` — binary data ([ADR 0024](../../decisions/0024-workflow-plumbing.md)): `Item.Binary` (name → `BlobRef{ID, Size, MimeType, FileName}`; items carry references only), the optional `Blobs` interface on `Input`, `PutBlob(ctx, in, r, meta)` and `OpenBlob(ctx, in, ref)` (`ErrUnsupported` without a blob store). `sdktest.Input` keeps blobs in memory (`Blobs` map by ID).
- `wait.go` — `Wait{Until, Resumable}`, the optional `Suspender` (on `Output`) and `Waker` (on `Input`) interfaces, `Suspend(out, w)`, `Resumed(in)` returning `Resume{Reason (timer|resumed|timeout), Data, By, At}`. A suspended run executes again with the same inputs when it wakes. `ExecutionInfo.ResumeURL` is the base of the execution's public resume URL. `sdktest.Input.Resume` simulates a woken run, `sdktest.Output.Wait` records `Suspend`.
- `usage.go` — `Usage{InputTokens, OutputTokens}`, the optional `UsageRecorder` on `Output`, `RecordUsage(out, u)` ([ADR 0035](../../decisions/0035-llm-node.md)): metered usage (LLM tokens) that the engine adds up into the node run's metrics, also when the run fails. `sdktest.Output.Usage` sums the calls.
- `respond.go` — `Response`, the optional `Responder` interface on `Output`, `Respond(out, r)` (`ErrUnsupported` when the engine cannot answer requests). Optional engine features are interfaces reached through helpers, so `Input` and `Output` keep their method sets ([ADR 0023](../../decisions/0023-triggers-and-durable-waits.md)). `sdktest.Output` records the last response.
- `peritem.go` — `PerItem`, `PerItemRoute` (route whole items to ports), `ErrorItem`, `RunErrorItem`.
- `json.go` — `DecodeJSON` (numbers stay exact).
- `credential.go` — `CredentialType`/`CredentialField` (validation, secret values), `CredentialSlot`, `Credential` (`String`, `Decode`; never prints its data), `ErrNoCredential`.
- `sdktest/` — in-memory `Input`/`Output` for unit-testing nodes.

## Interfaces / contracts

- `Node.Execute(ctx, in, out)` must honour `ctx` (timeouts and cancellation arrive there) and must not keep references to items after returning.
- `Description` carries `RunAlways` (run even with no input items, e.g. Merge, Loop) and `Idempotent` (the sweeper may re-run it after a crash, ADR 0013).
- **Value domain** ([ADR 0022](../../decisions/0022-one-way-doors.md)): nodes see nil, bool, string, `json.Number`, `[]any`, `map[string]any` everywhere: items, literal params, params computed by expressions (the engine converts results with `sdk.Value`; dates become RFC 3339 strings), state. Use `sdk.Int64`/`sdk.Float64`. Emitted values may be any JSON-encodable Go value.
- **Stability:** v0. `Input`/`Output` are implemented by the engine and `sdktest` only and may gain methods; node-side extensions are optional interfaces.
- `Input.Param(name, itemIndex)` returns the parameter for the item being processed (index as yielded by `Items` on the first input port), with expressions evaluated ([ADR 0016](../../decisions/0016-expression-semantics.md)). It is not random access: streaming may keep only the current item. `NodeParam(name)`/`NodeParamInto` are for item-independent params (batch size, field names, code): expressions see an empty `json`.
- `Description.Kind` is a string (`action` default, `trigger`, `loop`); `Description.Mode` (`perItem` default, `batch`) tells editors whether params can differ per item. `State()` is the node-private state written by the previous iteration (`Output.SetState`), used by Loop.
- `Description.Params` (JSON Schema subset, see the [schema module](schema.md)) is enforced: at save time on raw params (values with `{{ }}` pass), at run time on each evaluated expression result (code `invalid_param`). Unsupported keywords make `Register` panic, so authors notice at startup.
- `ParamValidator` (optional): `ValidateParams(params)` checks raw params at save time beyond the schema (e.g. Postgres: no expressions in SQL text).
- `DynamicOutputs` (optional): node types whose output ports depend on params (Switch) implement `OutputPorts(params)`; validation uses it instead of `Description.Outputs`.
- `Input.Credential(slot)` returns the decrypted credential assigned in the definition (`node.credentials`); `ErrNoCredential` if none. Slots and accepted types come from `Description.Credentials`.
- `Output.LoopDone()` is only meaningful for `KindLoop` nodes: it marks the final run, whose `done` items continue after the loop.
- **Errors:** explicit `Retryable`/`Permanent` wins; unclassified network timeouts are retryable, everything else permanent. Retries follow the node's `settings.retry`.
- `PerItem` loops over `main`, sets lineage, and applies `onError` per item (`continue` → error item on `main`, `errorOutput` → error item on port `error`, `stop` → the whole run fails with "item N: …").
- **Error items** are a data contract: per item `{"error": {"message", "code", "retryable", "itemIndex"}, "json": <input item>}` with lineage to it; per run (`RunErrorItem`) `{"error": {"message", "code", "retryable"}}`. `code` comes from `WithCode` (`"error"` by default; the engine uses `"expression"` and `"timeout"`).
- **Lineage** must refer to this run's input items; the engine fails the run on an invalid reference. Copies keep the whole item (`PerItemRoute`); Loop sets lineage for items read in the current run only; the Code node in batch mode assumes 1:1 when input and output counts match.
- `ExecutionInfo.IdempotencyKey()` is `{execution}:{node}:{scope}`, stable across attempts.
- `ExecutionInfo` also carries `WorkflowID`, `Mode` and the workflow's `Vars` (read-only; the Code node passes them to user code).

## Gotchas

- Decode persisted JSON (e.g. `State()`) with `DecodeJSON`, not `json.Unmarshal`: the latter turns numbers inside `any` into float64 and corrupts IDs above 2^53.
- `sdktest.Input.ParamFunc` simulates per-item expression results (`NodeParam` calls it with index -1); `sdktest` does not evaluate `{{ }}` itself. Like the engine it converts items, params and `ParamFunc` results with `sdk.Value`, so tests see `json.Number`, not Go literals.
- `ParamInto` decodes with exact numbers too (`DecodeJSON`); a plain `json.Unmarshal` there lost IDs above 2^53.
- `sdktest.Output` uses the field `Done` for the loop flag because a field named `LoopDone` would clash with the method.
