---
title: 0022 One-way doors settled before slice 2
status: current
summary: 'Decisions from the end-of-slice-1 review of the definition format, expression language, item model and node SDK: version ids hash executable content in an exact canonical form stored verbatim; stored versions are never rewritten but upgraded on load; nodes are referenced by id; credential references are objects; own date API instead of Go methods; one number domain; streaming-safe params; a separate SDK module; enforced param schemas; a richer error item.'
---

# 0022. One-way doors settled before slice 2

- **Status:** accepted
- **Date:** 2026-12-12

## Context

SPEC §16 names four contracts that become expensive to change once users
store workflows, Git repos hold them and third parties build nodes. The
[one-way doors review](../reference/one-way-doors-review.md) found the
weak spots (ids F, E and S in that page). This ADR records the decisions.
Where the review's recommendation was adjusted, that is stated.

## Decision

**Definition format**
- **Version id = SHA-256 of the executable content** (F1): `schemaVersion`,
  `nodes`, `connections`, `settings`. The workflow name and `ui` are not part
  of it, so renaming a workflow or moving nodes is not a new version. Node
  names stay in it: they are what people see in executions and errors.
- **Canonical form** (F2): RFC 8785 (JCS) with one change: numbers are
  normalized exactly (`1`, `1.0`, `1e0` → `1`; integers of any size keep all
  digits) instead of through doubles, so large ids survive. Nodes are sorted
  by id in the content. The content bytes are stored verbatim
  (`workflow_versions.content`), so every id is verifiable and loading does
  not depend on jsonb.
- **Stored versions are never rewritten** (F3). The id is computed once, at
  write time; loading never recomputes it. Older documents are upgraded in
  memory by a chain `upgrades[v]` (raw JSON v → v+1) before strict decoding.
  Versions written before this ADR keep their ids and load from `definition`.
- **Defaults are frozen per `schemaVersion`** (F7). Changing one requires a
  new `schemaVersion` whose upgrade writes the old value in explicitly. New
  fields are `omitempty`, and their zero value means the old behaviour.
- **Order** (F5): connections keep their order, which is meaningful (fan-in
  concatenation) and part of the hash. Ties between independent nodes are
  broken by node id instead of position in the `nodes` array, so that array's
  order means nothing. *Adjusted:* the review suggested sorting both arrays
  before hashing, but sorting connections would give two workflows with
  different fan-in order the same id. Co-editing (slice 5) converts to and
  from this format; the format itself is not ID-keyed.
- **Credential references are objects** (F6): `"credentials": {"auth": {"id": "…"}}`,
  so a portable name or environment remapping can be added. This is
  `schemaVersion` 2; version 1 documents (bare ids) are upgraded on parse.
- **Expressions reference other nodes by id** (F4), e.g. `nodes["n_http"]`.
  The editor shows and accepts names and translates them. Node names stay
  unique per workflow, for people.

**Expression language**
- **No Go methods** (E1): method calls on values are rejected at compile
  time. Dates get own functions (format patterns not tied to Go's layout,
  explicit time zones); `now().Local()`-style host leaks are impossible.
- **One rendering** (E2): `time.Time` renders as RFC 3339 in templates and
  as typed values alike.
- **Big integers are strings** in expressions (E3); non-finite results
  (`1/0`) are errors (E4); `{{ "{{" }}` is the escape for a literal `{{`,
  `\{{` and expr comments inside `{{ }}` are save errors (E5).
- **Semantics are pinned** (E6): a conformance corpus (expression → result
  or error) runs in CI; an `expr` upgrade that changes a result fails it.
  Expression semantics are versioned with `schemaVersion`.

**Item model and node SDK**
- **One value domain** (S1): nodes see nil, bool, string, `json.Number`,
  `[]any`, `map[string]any`, in items and in params, whether a param is
  literal or an expression. Helpers `sdk.Int64`/`sdk.Float64` convert.
  `sdktest` round-trips through JSON so tests see what production sees.
- **Streaming-safe params** (S2): `NodeParam(name)` for item-independent
  params; `Param(name, i)` is valid only for the item being processed.
- **Own module** (S3): `pkg/sdk` gets its own `go.mod` (Apache-2.0, stdlib
  only) and a v0 stability policy: `Input`/`Output` are implemented by the
  engine and `sdktest` only and may gain methods.
- **Param schemas are enforced at save time** (S4); a param containing an
  expression skips type checks at save time and is checked after evaluation.
- **Error items** (S8): `{"error": {"message", "code", "retryable",
  "itemIndex"}, "json": <original item json>}`.
- Smaller fixes: string node kinds and a declared `mode` (S5), items copied
  whole so lineage survives (S6), emitted lineage validated (S7).

## Consequences

- Positive: version ids are reproducible by any tool from the stored bytes;
  layout edits are free; Git sync and environment promotion have room to grow.
- Positive: workflows stop depending on Go's runtime surface; the SDK can be
  versioned and licensed apart from the engine.
- Negative: ids of versions written after this change differ from what the
  old scheme would have produced (only relevant for existing dev databases;
  their old versions keep their old ids).
- Negative: several SDK changes touch every node once.

## Alternatives considered

- **Hash the whole definition** (status quo): layout edits create versions
  and noisy Git history.
- **Plain RFC 8785**: numbers through doubles would corrupt integers above
  2^53 in params.
- **Key nodes and connections by id** (maps instead of arrays): changes every
  document and still needs an explicit fan-in order.
- **Keep Go methods in expressions and document them**: ties every stored
  workflow to Go's API and layout strings.
