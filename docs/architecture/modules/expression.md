---
title: expression module
status: current
summary: Parameter expressions — {{ }} parsing, expr-lang compilation, typed vs text evaluation, evaluation context, number normalization.
related_code:
  - internal/expression
---

# expression

## Responsibility

Compiles and evaluates `{{ … }}` expressions in node parameters
([ADR 0007](../../decisions/0007-expression-language.md),
[ADR 0016](../../decisions/0016-expression-semantics.md)). Pure: no IO, no
engine types. Used by workflow validation (syntax), graph compilation
(compile once per version) and the worker (evaluate per item).

## Key files

Package `cocon.xebi.io/internal/expression`.

- `expression.go` — `Compile`, `Check`, `Value` (`Eval`, `Dynamic`), `Env`, `Stringify`, `Normalize`; `now()`/`date()` with the workflow time zone.
- `expression_test.go` — semantics, errors, limits, dates.

## Interfaces / contracts

- `Compile(value, Options{Timezone})` walks maps and arrays; strings without `{{` and whole subtrees without expressions become literals (returned unchanged, `Dynamic() == false`).
- A string that is exactly one segment returns the typed result; mixed text returns a string (`Stringify`: null → "", numbers shortest, objects as JSON).
- `Env` = `json`, `item.index`, `vars`, `execution`. Unknown top-level names fail at compile time.
- Errors carry the path inside the parameter (`rules[1].condition: …`).
- `Normalize` converts `json.Number` to `int` / `float64` (integers beyond int64 stay `json.Number`); it copies, never mutates.

## Gotchas

- Limits: at most 2000 syntax nodes per expression; expr's memory budget stops huge allocations (`map(1..1e8, #)` fails). Expressions cannot do IO.
- Do not use `expr.Timezone`: in expr v1.18.2 it breaks method calls on the result (`date(…).Format(…)`). `now`/`date` are replaced by own functions.
- The `{{ }}` scanner understands quotes and nested braces; there is no escape for a literal `{{` yet.
