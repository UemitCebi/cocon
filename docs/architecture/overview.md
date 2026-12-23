---
title: Architecture Overview
status: current
summary: High-level shape of the system — components and how they interact.
---

# Architecture overview

See the [threat model](threat-model.md) for trust boundaries and operator
responsibilities, the [product spec](../SPEC.md) for scope and the
[engine design](../ENGINE.md) for execution semantics.

## Components

- **API server** — REST, MCP, review UI, authentication and authorization.
- **Workers** — claim node runs from Postgres, execute nodes and commit results.
- **Scheduler** — fires schedules, wakes durable waits and recovers expired leases.
- **Postgres** — definitions, versions, executions, queue and tenant policies.
- **Code sandbox** — [QuickJS in the worker process](modules/nodes-codenode.md), with a fresh VM per invocation.

One Go binary runs these roles (`cocon serve --role=api|worker|scheduler|all`).

## How a request/task flows

Manual run: `POST /v1/workflows/{id}/executions` → execution + trigger node run
inserted → worker claims → node executes → commit transaction stores outputs and
lets the pure planner enqueue the next ready nodes → repeat until terminal.

## Module index

- [cli](modules/cli.md) — binary, commands, roles, configuration, logging.
- [api](modules/api.md) — HTTP API and OpenAPI contract.
- [auth](modules/auth.md) — passwords, API tokens, roles and permissions.
- [store](modules/store.md) — Postgres access, RLS tenant scoping, migrations.
- [workflow](modules/workflow.md) — definition format, parsing, version IDs, structural validation.
- [engine/graph](modules/engine-graph.md) — compiled graph: order, fan-in, loops and scopes.
- [engine/planner](modules/engine-planner.md) — pure scheduling: enqueue, skip, finish.
- [expression](modules/expression.md) — `{{ }}` parameter expressions.
- [crypto](modules/crypto.md) — envelope encryption primitives.
- [credential](modules/credential.md) — encrypted credential vault.
- [netguard](modules/netguard.md) — guarded outbound HTTP client.
- [nodes/httpnode](modules/nodes-httpnode.md) — HTTP Request node and HTTP credential types.
- [nodes/pgnode](modules/nodes-pgnode.md) — Postgres node and `postgres` credential type.
- [nodes/codenode](modules/nodes-codenode.md) — Code node: JavaScript in a QuickJS sandbox.
- [engine/registry](modules/engine-registry.md) — installed node types.
- [engine/runner](modules/engine-runner.md) — start/cancel, workers, crash sweeper.
- [nodes/core](modules/nodes-core.md) — built-in core nodes.
- [sdk](modules/sdk.md) — public node SDK (`pkg/sdk`).

## Repository layout

```
cmd/cocon/          binary entry point
internal/cli/       command tree, server roles, config, logging
internal/api/       HTTP handlers and middleware
internal/workflow/  definition format, parsing, version IDs
internal/engine/    graph · planner · registry · runner (workers, sweeper)
internal/nodes/     built-in nodes
internal/store/     pgx + sqlc, migrations, RLS, node-run queue
pkg/sdk/            public node SDK
api/openapi.yaml    API contract
docs/               spec, engine design, ADRs, guides
spikes/             time-boxed experiments (queue, sandbox)
```

## Writing a node

Every node implements one small interface from `pkg/sdk`, a separate Go
module (`cocon.xebi.io/pkg/sdk`, standard library only, still v0):

```go
type Node interface {
    Describe() Description
    Execute(ctx context.Context, in Input, out Output) error
}
```

Most nodes process one item at a time, and `sdk.PerItem` does the looping,
lineage and per-item error handling for you. Nodes always see numbers as
`json.Number` (use `sdk.Int64`/`sdk.Float64`), and their `Params` JSON Schema
is enforced when a workflow is saved. Here is a trimmed version of the
built-in Set node:

```go
func (Set) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
    return sdk.PerItem(ctx, in, out, func(_ context.Context, in sdk.Input, i int, it sdk.Item) ([]sdk.Item, error) {
        var fields map[string]any
        if err := in.ParamInto("fields", i, &fields); err != nil {
            return nil, sdk.Permanent(err) // not retried
        }
        res := map[string]any{}
        maps.Copy(res, it.JSON)
        maps.Copy(res, fields)
        return []sdk.Item{{JSON: res}}, nil
    })
}
```

Errors are classified with `sdk.Retryable` or `sdk.Permanent`. Retries follow
the node's `settings.retry`. See the [SDK docs](modules/sdk.md)
for details.
