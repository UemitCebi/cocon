---
title: nodes/codenode module
status: current
summary: Code node (core.code@1) — user JavaScript in a fresh modernc QuickJS VM per invocation, with memory/time/stack limits, no host access and user errors as data.
related_code:
  - internal/nodes/codenode
---

# nodes/codenode

## Responsibility

The `core.code@1` node ([engine design §7.2](../../ENGINE.md)): runs user
JavaScript over the items in a sandbox ([ADR 0015](../../decisions/0015-code-node-modernc-quickjs.md)).

## Key files

Package `cocon.xebi.io/internal/nodes/codenode`.

- `sandbox.go` — `Sandbox` interface, `QuickJS` implementation, `Limits`/`DefaultLimits`, `CodeError`, `ErrTimeout`, `ErrMemoryLimit`; the JS prelude, harness and finalizer.
- `codenode.go` — `Code` node (`New()`, `NewWith(sandbox, limits)`), `ValidateParams`.
- `binary.go` — binary data for user code ([ADR 0044](../../decisions/0044-code-node-binary.md)): `binaryView` (metadata, and content with `readBinary`), `MaxReadBinary`, `outputBinary`/`knownBlobs` (returned files map back to input blob references by id).
- `codenode_test.go` — `TestNodeBinary` (metadata, text, base64, pass-through and renaming, invalid UTF-8, unknown ids), transforms, return shapes, error lines, limits (time, memory, stack), host access, VM isolation, node behaviour, save-time rejection through `graph.Compile` (on a `schemaVersion` 2 definition). Heavy tests set their own time limit instead of `DefaultLimits`, because `-race` on shared CI runners is slow.

## Interfaces / contracts

- Params: `code` (string, required), `mode` (`batch` default, or `perItem`), `readBinary` (`text` or `base64`, optional); all node-level (`NodeParamInto`). Description mode: `batch`.
- Lineage: `perItem` results point at their input item; in `batch` mode results get 1:1 lineage when the counts of input and output items match, otherwise none.
- `batch`: the code runs once as the body of `function (items, $vars, $execution)`; `items` is `[{ json }, …]`. It must return an array of `{ json: object }`.
- `perItem`: the code runs once per item as `function (item, $vars, $execution)` in its own VM. It returns an item, an array of items, or `null`/`undefined` (drops the item). Lineage and `onError` per item come from `sdk.PerItem`.
- **Binary data:** each item with files has `binary` (name → `{id, fileName, mimeType, size}`; `Input.Binary` in the sandbox, parallel to `Items`). With `readBinary` the node loads the content before the VM starts (`sdk.OpenBlob`) as `data`: UTF-8 text (invalid UTF-8 is a permanent error that suggests base64) or standard base64, at most `MaxReadBinary` (8 MiB) per invocation, shared by all items of a perItem run; more is a permanent error that points to `util.extractFromFile`. A returned item's `binary` must reference input files by `id` (`Result.Binary`); `fileName` and `mimeType` may change, the name may differ, `data` is ignored. Unknown ids are a permanent error: code cannot create files. Items returned without `binary` have none.
- `$vars` are the workflow's `settings.vars`; `$execution` is `{ id, workflowId, mode, nodeName, attempt }` (from `sdk.ExecutionInfo`).
- Output numbers are decoded exactly (`sdk.DecodeJSON`), like every other node.
- `console.log/info/warn/error/debug` go to the node run's logger (`source=console`), capped at 1,000 lines of 4 KB.
- Limits per invocation: 64 MB heap, 5 s, 5,000 JS call frames. CPU has no separate limit: the VM runs on one goroutine, so it uses at most one core for at most the time limit. User errors (`*CodeError` with the line in the user's code), timeouts and memory errors are permanent. If the run's own context ends (cancel, node timeout), the context error is returned so the engine decides.
- **Saved definitions are checked** (`sdk.ParamValidator`): `code` must be non-empty and must not contain `{{` (it would be compiled as an expression); `mode` must be `batch` or `perItem`.
- No host functions: no network, filesystem, timers, `require` or module loading (dynamic `import()` cannot load `std`/`os`). Idempotent: the same input gives the same output apart from `Math.random`/`Date`.

## Gotchas

- **Stack limit is in call frames, not bytes.** `VM.SetMaxStackSize` counts libc.TLS slots (~one per JS frame). The spike's `1<<20` let deep recursion overflow the goroutine stack, a fatal error that kills the whole process. The node keeps the library default (5,000), which throws a catchable `InternalError: stack overflow`. `TestUserErrors` covers recursion, deep `JSON.stringify` and deep `JSON.parse`.
- Inside the VM, numbers are IEEE doubles: integers above 2^53 lose precision when the code reads them. Pass large IDs as strings if code must touch them.
- Line numbers: the body of `new Function` starts at line 3 of its source in QuickJS; the harness subtracts 2.
- Errors QuickJS cannot allocate under memory pressure surface as a bare `null` exception and are reported as `ErrMemoryLimit`.
