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

- `expression.go` — `Compile`, `Check`, `Value` (`Eval`, `Dynamic`), `Env`, `Stringify`, `Normalize`; the method-call check and result check.
- `dates.go` — `now`, `date`, `formatDate`, `dateAdd`, `dateDiff`; LDML date patterns (`yyyy-MM-dd HH:mm`) converted to Go layouts.
- `expression_test.go` — semantics, errors, limits; `TestConformance` runs `testdata/conformance.json`.
- `testdata/conformance.json` — the conformance corpus: parameter → result or error. It pins the language ([ADR 0022](../../decisions/0022-one-way-doors.md)): an `expr` upgrade or code change that alters a result fails CI; such a change needs a new `schemaVersion`.

## Interfaces / contracts

- `Compile(value, Options{Timezone})` walks maps and arrays; strings without `{{` and whole subtrees without expressions become literals (returned unchanged, `Dynamic() == false`).
- A string that is exactly one segment returns the typed result; mixed text returns a string (`Stringify`: null → "", numbers shortest, dates RFC 3339, objects as JSON).
- **No Go methods:** method calls on values (`now().Format(…)`, `x.String()`) are compile errors. `duration()` and `timezone()` are disabled. Dates use the functions in `dates.go`; patterns are LDML letters (`yyyy`, `MM`, `dd`, `HH`, `mm`, `ss`, `.SSS`, `XXX`, `EEEE`, `MMMM`, `a`, `z`), literal text in single quotes, no digits. `date(s)` keeps an offset in `s` and reads values without one in the workflow zone; `formatDate` formats in the workflow zone unless a zone is given; `"Local"` is rejected. `dateAdd` is calendar-aware for days, weeks, months and years; `dateDiff` returns a float in milliseconds … weeks.
- **Results are checked:** non-finite numbers (`1/0`) and durations (date − date) are errors.
- **Escaping:** `{{ "{{" }}` produces a literal `{{`; `\{{` is reserved (save error); comments inside `{{ }}` are rejected.
- Map parameters are compiled and evaluated in key order, so the reported error is deterministic.
- `Env` = `json`, `item.index`, `vars`, `execution`, `state` (the workflow state snapshot, [ADR 0032](../../decisions/0032-sync-primitives.md)), `nodes` (`Env.Nodes`: per referenced node ID `{json, items}`, filled by the runner; [ADR 0045](../../decisions/0045-crystallization.md) step 0). `nodes` must be indexed with a literal ID (`nodes["a"]` or `nodes.a`); any other use is a compile error, so `NodeRefs(value)` lists every node a value reads before it runs. Unknown top-level names fail at compile time. `Options.Extra` allows further names, filled from `Env.Extra` (empty objects when not set); only declarative node templates use it (`params`, `response`, [ADR 0025](../../decisions/0025-declarative-nodes.md)). Built-in names cannot be overridden.
- Errors carry the path inside the parameter (`rules[1].condition: …`).
- `Normalize` converts `json.Number` to `int` / `float64`; integers beyond int64 become strings (exact, compared as text); it copies, never mutates.

## Gotchas

- Limits: at most 2000 syntax nodes per expression; expr's memory budget stops huge allocations (`map(1..1e8, #)` fails). Expressions cannot do IO.
- Do not use `expr.Timezone`; `now`/`date` are replaced by own functions that use the workflow zone.
- Integer arithmetic wraps on int64 overflow (expr's behaviour); money is float64, round explicitly (`round(x * 100) / 100`).
- There is no per-evaluation timeout; the memory budget (expr's default, 1e6, asserted by the corpus) bounds work, and the node timeout applies between evaluations.
- The `{{ }}` scanner understands quotes and nested braces.
