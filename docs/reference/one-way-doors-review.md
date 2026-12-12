---
title: One-way doors review (end of slice 1)
status: current
summary: Review of the four contracts that are expensive to change once users depend on them (definition format, expression language, item model, node SDK), with findings, decisions needed and fixes, before slice 2 starts.
---

# One-way doors review (end of slice 1)

SPEC §16 names four contracts that become expensive to change once
workflows are stored, Git repos hold them and third parties build nodes:
the **definition format**, the **expression language**, the **item model**
and the **node SDK**. This review was done on 2026-12-12, after the slice 1
Definition of Done was met and before slice 2 starts. Each finding has an id,
the place in the code, and what we do about it. Findings that need a design
decision are marked **decision**; the rest are fixes or notes.

## Definition format

| Id | Finding | Where | Action |
|---|---|---|---|
| F1 | The version hash covers `name` and `ui`, so moving a node or renaming the workflow makes a new version. | `internal/workflow/definition.go` (`Definition`, `VersionID`) | **decision**: hash executable content only |
| F2 | The canonical encoding is "what `encoding/json` produces": it depends on struct field order and keeps number literals as written (`1`, `1.0`, `1e2` hash differently). Drafts and versions are stored as `jsonb`, which rewrites numbers, so a hash recomputed from a loaded definition can differ from the stored id. External tools cannot reproduce ids. | `definition.go` (`Canonical`), `store/drafts.go`, migrations 00002/00006 | **decision**: specify the canonical form (RFC 8785/JCS), store canonical bytes verbatim |
| F3 | `graph.Compile` recomputes the version id from the parsed definition; with an upgrade step (v1 → v2) the id would no longer match the stored one. There is no upgrade chain. | `internal/engine/graph/graph.go` (`Compile`), `definition.go` (`Parse`) | fix: carry the stored id; hash only at write time; raw-JSON upgrade chain before strict decoding |
| F4 | Planned `nodes["Name"]` references nodes by display name: renames break expressions (a known n8n pain point). Not implemented yet. | ENGINE.md §6.4 | **decision**: reference by node id |
| F5 | The order of the `nodes` and `connections` arrays changes execution (fan-in order, topological ties), although SPEC §5.2 calls the format ID-keyed for co-editing. | `graph.go`, ADR 0013 | **decision**: keep arrays and make order explicit, or key by id |
| F6 | Credential references are bare tenant-local ids (`"slot": "<id>"`); Git sync and dev → prod promotion need remappable references. | `definition.go` (`Node.Credentials`) | **decision**: object references (`{"id": …}`) |
| F7 | Defaults (timeouts, `onError`, backoff, `saveData`) are not written into versions; changing one changes published versions. | `definition.go`, ADR 0013 | fix (docs): defaults are frozen per `schemaVersion` |
| — | Strict unknown fields are fine if every new field is `omitempty` with the old behaviour as zero value; node `type@version`, id rules, free-form `ui`, static `vars` are fine. A `disabled` flag can be added later. | | note |

## Expression language

| Id | Finding | Where | Action |
|---|---|---|---|
| E1 | Every exported Go method is reachable: `now().Format("2006-01-02")`, `now().Local()` (leaks the host time zone), `duration()` renders as nanoseconds. Users would store Go layouts and method names. | `internal/expression/expression.go` | **decision**: own date API, Go methods blocked |
| E2 | `time.Time` renders as `2026-12-12 10:00:00 +0100 CET` in templates but RFC 3339 as a typed value. | `expression.go` (`Stringify`) | fix: RFC 3339 everywhere |
| E3 | Integers beyond int64 stay `json.Number`: `json.big == "1000…"` is silently false, `json.big + 1` fails with a Go type name, `.String()` works and would be relied on. | `expression.go` (`Normalize`) | fix: big integers become strings |
| E4 | `{{ 1/0 }}` yields `+Inf` (obscure JSON error later); int overflow wraps silently. | `expression.go`, `runner/worker.go` | fix: reject non-finite results; document overflow |
| E5 | No escape for a literal `{{` (Mustache/Jinja payloads); the scanner mis-splits `{{ /* }} */ 1 }}`. | `expression.go` (scanner) | fix: `{{ "{{" }}` documented as the escape, `\{{` reserved (save error), comments rejected |
| E6 | Nothing pins expression semantics: an `expr` upgrade could silently change stored workflows. | `go.mod`, `definition.go` | fix: conformance corpus every upgrade must pass; semantics versioned by `schemaVersion` |
| — | Map params are evaluated in random order, so the first error reported varies. | `expression.go` | fix: sorted keys |
| — | Strict null access (`json.missing.x` fails), no coercion, float64 money, no per-evaluation timeout (worst case measured ~30 ms), `now()` differs per attempt, ENGINE §6.1 says int64 where code uses int. | | note / docs |

## Item model and node SDK

| Id | Finding | Where | Action |
|---|---|---|---|
| S1 | Number types depend on the source: items and literal params are `json.Number`, `{{ 5 }}` gives `int`, emitted items hold any Go type, `sdktest` passes raw Go literals. Third-party type switches would freeze this. | `runner/items.go`, `worker.go`, `pkg/sdk/sdktest` | **decision**: one value domain (`json.Number` for numbers) |
| S2 | `Param(name, itemIndex)` needs random access to items, which contradicts the promise that streaming comes without an API change. | `pkg/sdk/sdk.go`, `worker.go` | **decision**: add `NodeParam(name)`; `Param(name, i)` only for the current item |
| S3 | `pkg/sdk` lives in the AGPL root module: third parties `go get` the engine, inherit its Go floor, and SDK and engine cannot be versioned apart. No stability policy. | `go.mod`, `pkg/sdk` | **decision**: own module, v0 stability policy |
| S4 | `Description.Params` (JSON Schema) is never enforced at save time; no rule for expressions in typed params. | `workflow/validate.go` | **decision**: enforce, skipping type checks for expression params |
| S5 | `Kind` serialises as an integer; SPEC's `Mode` (perItem/batch) is missing from `Description`. | `pkg/sdk/sdk.go` | fix: string kinds, add `Mode` |
| S6 | Item copies keep only `JSON` and lose lineage (and future binary): If/Filter/Switch, Loop, batch Code. | `pkg/sdk/peritem.go`, `nodes/core/loop.go`, `nodes/codenode` | fix |
| S7 | Emitted lineage is not validated. | `worker.go` (`Emit`) | fix |
| S8 | The error item shape `{"error":{"message"}}` is a public data contract and drops the original item. | `pkg/sdk/peritem.go` (`ErrorItem`) | **decision**: shape of error items |
| — | `Emit` returns no error (document), binary is additive (reserve the `binary` key), stored jsonb loses key order (document), SPEC §6.1 idempotency key text is outdated, per-item retry re-sends succeeded items, triggers/Wait should be optional interfaces. | | note / docs |

## Outcome

Decided in [ADR 0022](../decisions/0022-one-way-doors.md). Implementation:
definition format (F1–F7) first, then expressions (E), then item model and
SDK (S).
