---
title: wfstate module
status: current
summary: Workflow state contract (ADR 0032) — key and size limits, merging staged changes, comparing values for max/min, and the Reader/Writer interfaces the run's input and output implement for core.setState, and the seen-key contract of core.dedupe (ADR 0040); saving lives in store, exposure in runner.
related_code:
  - internal/wfstate
---

# wfstate

## Responsibility

Lets the core `core.setState@1` node read the execution's state snapshot and
stage changes, without putting workflow state into the public node SDK
([ADR 0032](../../decisions/0032-sync-primitives.md)). Same pattern as
[subworkflow](subworkflow.md). The runner implements the interfaces; the store
saves the changes when the execution succeeds.

## Key files

Package `cocon.xebi.io/internal/wfstate`.

- `wfstate.go` — limits (`MaxKeys` 100, `MaxBytes` 64 KiB, `MaxKeyChars` 64), `CheckKey`, `Check` (validates a whole state and returns its JSON), `Apply` (merges writes; `null` removes a key), `Compare` (numbers exactly via `big.Rat`, two RFC 3339 strings as times, other strings as text; anything else `ErrMixedKinds`), `Reader` (`WorkflowState()`), `Writer` (`SetWorkflowState(writes)`).
- `seen.go` — deduplication ([ADR 0040](../../decisions/0040-deduplication.md)): `SeenWritesKey` (`$seen`, the reserved entry of staged writes), limits (`MaxScopeChars` 64, `MaxSeenPerRun` 10,000, `DefaultTTLDays` 90, `MaxTTLDays` 3650), `SeenWrites`/`SeenScope` with `Merge` (union, longer TTL), `SplitWrites` (staged JSON → state changes and seen keys), `HashKey` (hex SHA-256), `SeenReader` (`SeenKeys(ctx, scope, hashes)`), `SeenWriter` (`MarkSeen(scope, hashes, ttlDays)`).
- `wfstate_test.go` — comparison, limits, merging.

## Interfaces / contracts

- `Reader.WorkflowState` returns a copy of the snapshot taken when the execution started (numbers as `json.Number`); writes of earlier nodes are not visible.
- `Writer.SetWorkflowState` adds to the run's staged changes; the runner stores them (redacted) with the node run as `node_runs.state_writes`.
- Keys match `[A-Za-z_][A-Za-z0-9_]*` so `state.<key>` works in expressions; `$seen` can therefore never be a state key.
- `SeenReader.SeenKeys` returns no keys in test executions; `SeenWriter.MarkSeen` stages keys in `$seen` of the run's state writes, saved with the state when the execution succeeds.

## Gotchas

- Dates without a time (`2026-01-01`) are not RFC 3339 and compare as text, which orders them correctly only in the same format.
