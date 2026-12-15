---
title: schema module
status: current
summary: Infers JSON Schemas (2020-12 subset) from output items — union types, required fields, integer vs number, date-time, depth/size limits — for field pickers and the API's per-port schemas.
related_code:
  - internal/schema
---

# schema

## Responsibility

Describes the shape of a port's items as a JSON Schema (ENGINE.md §6.5,
[ADR 0006](../../decisions/0006-typed-items-data-model.md)): the basis for
field pickers, autocomplete, design-time checks and the AI agent.

## Key files

Package `cocon.xebi.io/internal/schema`.

- `schema.go` — `Schema` (`type`, `format`, `properties`, `required`, `items`, `x-cocon-truncated`), `Types`, `Infer(value)`, `InferItems(storedItems)`, `Merge`, `Marshal`.
- `validate.go` — `Validator` for node parameter schemas ([ADR 0022](../../decisions/0022-one-way-doors.md)): `CompileValidator`, `Validate(value, lenient)`, `Property(name)`. Supported keywords: `type`, `enum`, `const`, `required`, `properties`, `additionalProperties`, `items`, `minimum`, `maximum`, `exclusiveMinimum`, `exclusiveMaximum`, `minLength`, `maxLength`, `minItems`, `maxItems`, `pattern`; annotations and `x-*` are ignored; anything else is a compile error. An unknown parameter's problem lists the declared ones (`is not a known parameter (known: fields, keepOtherFields)`), so authors, often agents, fix the name without another lookup. Bounds in error messages are written without exponents (`must be at most 31622400`). `lenient` (save time) accepts any string containing `{{` in place of any value.

Used by `internal/engine/runner/schemas.go` (`inferSchema`) for every stored output and the trigger's input; stored by the store in `node_run_outputs.schema`.

## Interfaces / contracts

- Sample: the first `MaxItems` (100) items of a port and the first 100 elements of each array; an empty port has no schema.
- Types: `null`, `boolean`, `integer`, `number`, `string`, `object`, `array`; several observed types become a sorted array (`["null","string"]`). `integer` and `number` together become `number`. Integers beyond 64 bits stay `integer`.
- Objects: `properties` merged across items; `required` lists the properties present in every sampled object.
- Strings get `format: date-time` only if every sampled string is RFC 3339.
- Limits: depth 8 and 100 properties per object; beyond them parts are omitted and `x-cocon-truncated: true` is set.
- `Merge` never modifies its inputs. Stored schemas come back from `jsonb` with keys reordered: compare semantically.

## Gotchas

- Schemas describe the redacted items (secrets replaced) — only property names and types are kept, never values.
- The API's "latest" schema is per node and port over the last 50 executions; a node not run recently has none.
