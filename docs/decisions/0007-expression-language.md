---
title: 0007 expr-lang/expr as expression language
status: current
summary: Parameter expressions use expr-lang/expr; anything beyond expressions goes to the JavaScript Code node.
---

# 0007. expr-lang/expr as expression language

- **Status:** accepted
- **Date:** 2026-12-11

## Context

Node parameters need expressions (`{{ json.email }}`). The language is embedded in every saved workflow, so changing it later breaks them. Expressions run often and, with multiple tenants, must be safe.

## Decision

We will use `github.com/expr-lang/expr` for parameter expressions, compiled once per workflow version and evaluated per item. Heavier logic belongs in the Code node (ADR 0008).

## Consequences

- Fast, side-effect free, memory-safe, typed; good fit with port schemas.
- Users familiar with n8n's JavaScript expressions must learn a slightly different syntax; documentation and editor autocomplete must compensate.

## Notes

- Embedding, context, number conversion and error rules: [ADR 0016](0016-expression-semantics.md).

## Alternatives considered

- **goja (JavaScript)** — familiar, but slower and needs sandboxing for every expression.
- **CEL** — safe and standard, less ergonomic for data wrangling.
