---
title: engine/registry module
status: current
summary: Installed node types — registration at startup, lookup by type@version for validation and execution, descriptions for the API.
related_code:
  - internal/engine/registry
---

# engine/registry

## Responsibility

Maps `type@version` references to `sdk.Node` implementations. It is built once
at startup (`registry.New().Register(core.All()...)`) and read-only afterwards,
so lookups need no locking.

## Key files

Package `cocon.xebi.io/internal/engine/registry`.

- `registry.go` — `New`, `Register`, `Lookup`, `Node`, `ParamSchema`, `Descriptions`, `CredentialTypes` (sorted, for the API).
- `registry_test.go` — params checked against the schema at compile time (example: `core.wait` `seconds` above its maximum); unsupported schema keywords panic.

## Interfaces / contracts

- `Register` compiles each type's `Params` schema (`schema.CompileValidator`) into `TypeInfo.CheckParams` (save time, expressions pass) and `ParamSchema(ref)` (the worker checks evaluated values). It panics on duplicate or invalid types and on unsupported schema keywords: that is a programming error found at startup, not a runtime condition.
- `Lookup` implements `workflow.TypeResolver` (ports, kind, `RunAlways`, `Idempotent`; `OutputsFor` for nodes implementing `sdk.DynamicOutputs`, `ValidateParams` for `sdk.ParamValidator`), so validation and graph compilation use the same source of truth as execution.
- `RegisterCredentialTypes` / `CredentialType` hold the credential types (used by the vault); node credential slots go into `TypeInfo.CredentialSlots` for validation.
- Several versions of one type can coexist (`core.set@1`, `core.set@2`).
