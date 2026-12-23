---
title: Good first issue drafts
status: draft
summary: Five small documentation and test contributions with starting files, acceptance criteria and local checks for maintainer review.
---

# Good first issue drafts

These are proposals for the maintainer. Check for an existing issue or
PR before filing one with the `good first issue` label. Each section can
stand alone as an issue. The [contributor guide](../../CONTRIBUTING.md)
covers the common PR checks.

## Define the five terms a new workflow author meets first

The [glossary](../meta/glossary.md) has a heading but no entries. A new
author should be able to tell a saved workflow from a run of that workflow.

- Add alphabetical entries for **draft**, **execution**, **fixture**,
  **node run** and **published version** in `docs/meta/glossary.md`.
- Use one or two sentences each. Show how a single execution can have
  several node runs, and explain which version changes when a draft is edited.
- Link to the [workflow guide](../guides/workflows-as-code.md) and
  [engine design](../ENGINE.md) for details. Keep the existing front matter.

Run `task docs` and check that the new links work.

## Show SDK users how to preserve a large JSON ID

`pkg/sdk/json_test.go` tests the behavior of `DecodeJSON`. Give Go
documentation readers a runnable example of why it matters.

- Add `ExampleDecodeJSON` in package `sdk_test` beside the existing test.
- Decode an item with the numeric ID `9007199254740993` and print the value
  read from the item. Include an `Output:` comment with the exact digits.
- Keep the SDK independent of `internal/`. Link the example from the
  [SDK page](../architecture/modules/sdk.md). No API changes are needed.

Run `(cd pkg/sdk && go test -run '^(TestDecodeJSONKeepsLargeIntegers|ExampleDecodeJSON)$' -v)`
and confirm that both names appear.

## Cover a quoted newline in CSV imports

`TestExtractCSV` in `internal/nodes/util/util_test.go` covers an embedded
delimiter and a headerless file. A quoted note can also span two lines.

- Add a case under `TestExtractCSV` with a header, a quoted multiline note
  and a second record. Use the existing in-memory file helper.
- Check that the output has two items, the first note contains the newline
  and the second record has the correct fields. Keep numeric-looking IDs
  such as `001` as text.
- Add a sentence on quoted fields to the
  [utility node reference](../architecture/modules/nodes-util.md).

Run `go test ./internal/nodes/util -run '^TestExtractCSV' -v`.

## Test CLI expiry formatting with a non-UTC clock

`TestParseExpiry` in `internal/cli/login_test.go` uses a UTC clock with
whole seconds. `parseExpiry` in `internal/cli/login.go` also normalizes
the result to UTC and truncates fractional seconds.

- Use a fixed clock with a nonzero offset and fractional seconds. Test a
  positive duration that crosses midnight, such as `90m`.
- Check the exact instant, UTC location and zero nanoseconds. Do not rely
  on the machine's time zone or a running server.
- Document the rounding behavior on the [CLI page](../architecture/modules/cli.md).
  Leave the accepted duration syntax unchanged.

Run `go test ./internal/cli -run '^TestParseExpiry$' -v`.

## Contrast one calendar day with 24 hours at the autumn clock change

The expression corpus covers Berlin's spring transition. Add the reverse
case to `internal/expression/testdata/conformance.json` so workflow authors
can see why adding a day and adding 24 hours sometimes differ.

- Start at noon on 24 October 2026 with `tz` set to `Europe/Berlin`.
  Add one day in one case and 24 hours in another.
- Check the local times on 25 October. A calendar day preserves noon,
  while 24 elapsed hours lands at 11:00. Both results use the new offset.
- Explain the distinction on the [expression page](../architecture/modules/expression.md).
  Preserve existing cases and semantics as required by
  [ADR 0022](../decisions/0022-one-way-doors.md).

Run `go test ./internal/expression -run '^TestConformance$' -v`.
