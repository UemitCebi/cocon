---
title: 0040 Deduplication across executions
status: current
summary: The node core.dedupe@1 passes on only items whose key (an expression, string or number) the workflow has not seen before, and the first of equal keys within a run. Keys are stored as SHA-256 hashes per workflow and scope in workflow_seen_keys with an expiry (ttlDays, default 90). They are staged with the run's state writes and saved only when the execution succeeds, in the transaction that saves the state, so a failed item comes through again; a dedupe-only run does not touch the workflow state. Test executions see no saved keys and save none. The hourly retention job prunes expired keys.
---

# 0040. Deduplication across executions

- **Status:** accepted
- **Date:** 2026-12-17

## Context

ADR 0032 made a polling trigger "schedule + state" and deferred
deduplication to the first connector that needs it. That is IMAP (next):
a mailbox's UIDs give a cursor, but the cursor resets when the mailbox's
UIDVALIDITY changes, and overlapping or retried runs can see a message
twice. RSS feeds and APIs without an `updated_at` have the same problem:
the workflow must skip items it already handled, by an identity, across
executions. The state object (64 KiB) is too small to hold every ID seen.

## Decision

- **Node `core.dedupe@1`** (batch, transform, idempotent): params `key`
  (per item, string or number; null, empty or other kinds fail the node),
  `scope` (optional, at most 64 characters, separates sets of keys in one
  workflow) and `ttlDays` (1–3650, default 90). It emits, with lineage,
  the first item of each key that the workflow has not seen in the scope.
- **Storage:** table `workflow_seen_keys` (workflow, scope, SHA-256 of the
  key, `expires_at`; forced RLS; deleted with the workflow). Hashes keep
  rows small and keep personal data such as email addresses out of the
  table.
- **Saved on success, like state.** The node stages the new keys in the
  run's state writes under the reserved entry `$seen`, which is not a
  valid state key. They are saved in the transaction that finishes a
  succeeded execution, together with the state; a failed or cancelled
  execution saves none, so its items come through again (at-least-once).
  Retries carry staged keys over like state writes. When the state save
  fails (`state_conflict`), no keys are saved either. A run that stages
  only keys does not save state, so it cannot cause a `state_conflict`.
- **Overlap:** keys are inserted with `ON CONFLICT … GREATEST(expires_at)`.
  Two overlapping executions may both pass the same new key; the schedule
  default (skip on overlap) avoids that in practice.
- **Limits:** at most 10,000 distinct keys per run; larger inputs are
  split (Loop).
- **Tests:** test executions see no saved keys (only in-run duplicates are
  dropped) and save none, so fixtures do not depend on live runs.
- **Retention:** `prune_seen_keys(limit)` (`SECURITY DEFINER`, owned by
  `cocon_queue`) deletes expired keys in the hourly retention job.

## Consequences

- "Process each new email / feed entry / record once" is: source → `core.dedupe`
  → processing, with no extra bookkeeping.
- At-least-once, not exactly-once: a run that fails after a side effect
  repeats it. Nodes with side effects should be idempotent where they can.
- Keys cannot be listed or edited through the API yet (they are hashes);
  to re-process, use a new `scope` or wait for the expiry.
- Fixtures cannot seed seen keys yet.

## Alternatives considered

- **Keys in the workflow state:** limited to 64 KiB and rewritten on every
  save. Rejected.
- **Save keys when the node runs:** a later failure would skip items
  forever. Rejected, as for state in ADR 0032.
- **Store the keys in clear:** easier to inspect, but keeps personal data
  (message IDs, addresses) for months. Rejected for hashes.
- **Dedup as a setting on every trigger/source node:** spreads the logic
  over connectors and hides it from the graph. Rejected for one node.
