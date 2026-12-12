---
title: 0016 Expression syntax and evaluation semantics
status: current
summary: "{{ … }} segments in string parameters; a lone segment keeps its type, mixed text renders a string; context json/item/vars/execution; JSON numbers become int or float64; strict boolean conditions; errors are permanent."
---

# 0016. Expression syntax and evaluation semantics

- **Status:** accepted
- **Date:** 2026-12-11

## Context

[ADR 0007](0007-expression-language.md) chose `expr-lang/expr` as the
language. How expressions are embedded in parameters, what they can see and
how values convert is just as much a one-way door: every saved workflow
depends on it (SPEC §16).

## Decision

1. **Syntax.** Any string inside a node's `params` (at any depth of objects and
   arrays) may contain `{{ … }}` segments in expr-lang. Inside a segment,
   quoted strings and balanced braces may contain `}}`
   (`{{ {a: 1}.a }}`, `{{ "}}" }}`). There is no escape for a literal `{{`
   yet.
2. **Typed or text.** A string that is exactly one segment (surrounding
   whitespace allowed) evaluates to the expression's value with its type
   (number, boolean, object, list, null). Otherwise every segment is rendered
   as text and concatenated: `null` → empty, numbers in shortest form, objects
   and lists as JSON.
3. **Context.** `json` (current item), `item.index`, `vars` (workflow
   `settings.vars`, static values, immutable per execution), `execution`
   (`id`, `mode`, `startedAt`, `workflowId`, `versionId`) and expr's builtins.
   `now()` and `date()` use the workflow's `settings.timezone` (default UTC).
   Unknown top-level names are compile errors. `nodes["Name"]` and `env` are
   planned additions (ENGINE.md §6.4).
4. **Item index.** `Param(name, i)` evaluates against item `i` of the node's
   first input port.
5. **Numbers.** JSON numbers become `int` when they are integers that fit in
   64 bits, otherwise `float64`; larger integers stay exact text. So
   `json.age > 18` works, and IDs above 2^53 survive `{{ json.id }}`.
6. **Validation.** Every expression is compiled when a version is validated;
   syntax and unknown names are save-time errors with the parameter path.
   Programs are compiled once per version (with the compiled graph).
7. **Errors.** An evaluation error is a permanent node error naming the
   parameter path (`parameter fields: r: …`); `onError` applies per item in
   per-item nodes.
8. **Conditions** (IF, Filter, Switch) must evaluate to `true` or `false`;
   anything else is an error, not "truthy".

## Consequences

- Workflows read like n8n's (`{{ … }}`), but the language inside is expr, not
  JavaScript; the Code node covers the rest.
- Strict conditions surface mistakes early instead of silently routing items.
- Adding `nodes[...]`/`env` later is backwards compatible; changing rules 1–5 is not.
- expr's own `Timezone` option is not used: in v1.18.2 it fails when a method
  is called on the result (`date(…).Format(…)`); cocon provides `now()` and
  `date()` itself.

## Alternatives considered

- **Whole parameter is an expression when it starts with `=`** (n8n style) —
  extra marker without benefit; the lone-segment rule gives typed values too.
- **Truthy conditions** — convenient, but `"false"` and `0` behave surprisingly.
- **float64 for all numbers** — simpler, but corrupts large IDs (ADR 0006).
