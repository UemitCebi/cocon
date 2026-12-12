---
title: workflow module
status: current
summary: Workflow definition format — strict parsing, canonical encoding, content-addressed version IDs, structural validation.
related_code:
  - internal/workflow
---

# workflow

## Responsibility

Owns the workflow definition format ([spec §5.2](../../SPEC.md)): Go types,
strict parsing, canonical JSON, version IDs ([ADR 0009](../../decisions/0009-versioning-draft-publish.md))
and **structural** validation. It knows nothing about execution, storage or
HTTP. Graph-level rules (cycles, loops, reachability) live in
[engine/graph](engine-graph.md).

## Key files

Package `cocon.xebi.io/internal/workflow`.

- `definition.go` — `Definition`, `Node`, `Connection`, settings; `Parse`, `Canonical`, `VersionID`.
- `types.go` — `TypeRef` (`http.request@1`), `TypeInfo` (kind, port names, `OutputsFor` for parameter-dependent outputs, `RunAlways` run policy, `Idempotent`), `TypeResolver`, `StaticTypes`; well-known port names.
- `validate.go` — `Validate` → `Issues` (severity, code, path, message), `ValidationError`.
- `workflowtest/` — node type fixtures and a compact `Def(nodes, edges...)` builder for tests.

## Interfaces / contracts

- `Parse` rejects unknown fields, trailing data and any `schemaVersion` other than 1; numbers in `params` are kept as `json.Number` (no precision loss).
- `VersionID` = `"sha256:" + hex(sha256(Canonical()))`; independent of whitespace and key order; includes the `ui` section.
- Issue paths are JSON-path-like (`nodes[2].settings.retry.maxAttempts`) so a UI can highlight fields. Errors block publish/run; warnings do not.
- Structural rules: required/unique node IDs (`[A-Za-z0-9_-]{1,64}`) and names (names are referenced from expressions), installed node types, at least one trigger, valid settings (`onError`, retry 1–10 attempts, durations ≤ 24h, IANA time zone, `saveData`), existing nodes/ports in connections, no duplicate connections or self-loops. The `error` output port exists only with `onError: errorOutput` (warning if unconnected).
- Every expression in `params` is compiled ([internal/expression](expression.md)); syntax errors and unknown names are `expression` errors at `nodes[i].params.<name>`. `settings.vars` must be static (no `{{ }}`).
- Credentials: every key of `node.credentials` must be a slot of the node type; required slots must be set. Whether the credential exists is checked at run time.
- Node types with `TypeInfo.ValidateParams` check their raw params; errors are reported at `nodes[i].params`.
- Node types with `TypeInfo.OutputsFor` (Switch) get their output ports from the node's params; an error there is reported at `nodes[i].params`.

## Gotchas

- `TypeInfo` is derived from SDK descriptions by `engine/registry`; `workflowtest` provides fixtures for tests.
- Parameter schemas (`Description.Params`) are not validated yet.
