---
title: 0023 Trigger model, webhooks, schedules and durable waits
status: current
summary: Workflows are switched active explicitly; active workflows fire their live published version from webhooks (/v1/hooks/{tenant}/{path}, credential-based auth, three response modes, body limit, rate limit, dedup) and schedules (cron or interval, in the workflow time zone, catch-up once, skip on overlap, claimed with SKIP LOCKED). Node runs can wait durably (status waiting, woken by time or by a resume request) through optional SDK interfaces.
---

# 0023. Trigger model, webhooks, schedules and durable waits

- **Status:** accepted
- **Date:** 2026-12-13

## Context

Slice 1 starts executions only by API call (manual trigger). Slice 2a
([SPEC §4.3](../SPEC.md#43-slice-2--production-use)) adds the triggers that
make cocon usable unattended: webhooks and schedules. It also adds waits
that outlive a worker: a Wait node that pauses for hours, and approvals that
wait for a person. These choices shape the public URL space, the database
schema of the queue and the node SDK, so they are recorded together.

## Decision

**Activation**
- A workflow has an `active` switch, separate from publishing. Only an
  active workflow with a published version has live webhooks and schedules.
  Publishing does not activate; deactivating stops new trigger firings but
  does not touch running executions.
- Each trigger firing runs the version that is published **at that moment**,
  so a rollback takes effect for the next firing. Trigger registrations
  (webhook paths, schedule specs) are synced from the published version in
  the same transaction as activate, publish and rollback. A conflict (for
  example a webhook path already used by another active workflow) fails that
  operation with 409.
- Activating, deactivating and publishing need `workflow:publish`.

**Webhooks** (`core.webhookTrigger`)
- URL: `/v1/hooks/{tenant-slug}/{path}`. `path` is a node parameter
  (unique per tenant and method among active workflows). Without it the
  engine generates a random path once and keeps it for that workflow and
  node across versions and deactivation.
- The request is resolved across tenants by a `SECURITY DEFINER` function
  (like the queue claim, ADR 0014); everything after runs with RLS.
- Authentication through the node's `auth` credential slot: `httpHeader`
  (header name and value), `httpBasic` or `webhookHmac` (HMAC-SHA256 or
  SHA-1 of the raw body; `plain` format with configurable header, prefix and
  hex/base64 encoding, as GitHub uses, or `stripe` format with timestamp
  tolerance). No credential means no authentication and a save-time warning.
  Failed authentication answers 401 without starting anything.
- The trigger emits one item: `method`, `path`, `headers` (lower-case, the
  header used for authentication removed), `query`, `body` (parsed JSON,
  form fields, or text; non-UTF-8 bodies as `bodyBase64` until binary items
  arrive in 2b).
- Response modes (`responseMode`): `immediately` (default; 202 with the
  execution id), `lastNode` (wait for the execution and return the first or
  all items of the node run that finished last), `responseNode` (wait for a
  `core.respondToWebhook` node). Waiting is bounded by
  `COCON_WEBHOOK_RESPONSE_TIMEOUT` (default 30 s), after which the caller
  gets 202 with the execution id. A failed execution answers 500 with the
  execution id only, never the error text.
- Protection: request body limit `COCON_WEBHOOK_MAX_BODY` (default 1 MiB,
  413 above); a token-bucket rate limit per webhook in the API process
  (`rateLimitPerMinute` parameter, default `COCON_WEBHOOK_RATE_LIMIT`;
  429 above); optional deduplication by a request header (`dedupHeader`):
  a repeated value within 24 h answers 200 with the first execution id and
  starts nothing.
- `core.respondToWebhook` passes its items through and records the response
  (status, headers, body) once per execution, in the transaction that
  completes the node run. Outside webhook executions it does nothing.
- The waiting API process learns about responses and finished executions by
  `LISTEN cocon_execution_events` (one connection per process).

**Schedules** (`core.scheduleTrigger`)
- `cron` (5 fields or `@hourly`-style descriptors, minute resolution) or
  `interval` (Go duration, at least 1 minute), evaluated in the workflow's
  time zone (`settings.timezone`, default UTC). Parsing uses
  `robfig/cron/v3` (MIT); evaluation is ours.
- A `schedules` row per active trigger stores `next_run_at`. The scheduler
  role lists due rows across tenants, then for each one locks the row with
  `FOR UPDATE SKIP LOCKED` in a tenant transaction that also creates the
  execution and moves `next_run_at`. Several schedulers are safe without
  leader election, and a firing is never lost or doubled.
- **Catch-up once:** after downtime a missed schedule fires once, then the
  next time is computed from now.
- **Overlap:** `skip` (default) does not start a new execution while the
  previous one of the same trigger is running or waiting; `allow` starts it.

**Durable waits**
- A node run can **suspend** instead of finishing: status `waiting` with a
  wake time (`available_at`) and, for resumable waits, no wake time or a
  timeout. Waiting runs hold no worker, lease or connection and do not count
  against the tenant cap. An execution with no queued or running runs but at
  least one waiting run has status `waiting`.
- The scheduler wakes due waits (status back to `queued`). A resume request
  (`POST /v1/executions/{id}/resume` with `execution:resume`, or the
  unauthenticated resume URL with the execution's resume token) wakes a
  resumable wait at once and attaches its data.
- The woken run executes again with the same inputs and sees why it woke
  (`timer`, `resumed` with data, or `timeout`). Nodes use this through
  **optional SDK interfaces** reached by helpers (`sdk.Suspend`,
  `sdk.Resumed`, `sdk.Respond`), so `Input`/`Output` keep their method sets
  and third-party implementations keep compiling.
- Resume token: random per execution, available to expressions as
  `execution.resumeUrl` (`{COCON_PUBLIC_URL}/v1/resume/{execution id}/{token}`,
  the waiting node id appended), so earlier nodes can send it out.
- `core.wait` gains modes `duration` (default; durable above a few seconds),
  `until` and `resume` (optional timeout). `core.approval` waits for a
  resume with `{"approved": bool, ...}` and emits on port `approved` or
  `rejected` (timeouts go to `rejected`).
- Cancelling an execution cancels its waiting runs.

## Consequences

- Webhook latency in the response modes that wait depends on the queue; the
  transaction round trip is reduced by sending `set_config` with `BEGIN`.
- The rate limit and the LISTEN fan-out are per API process. With several
  API processes, the effective rate limit is per process; a shared limit
  needs Valkey later (SPEC §12).
- Resume tokens are stored in plain text in `executions` (they must be
  readable by every worker that evaluates `execution.resumeUrl`). They are
  scoped to one execution and tenant; anyone with database access can do far
  more anyway.
- A suspended run reruns its node on wake. Nodes that suspend must be
  written for that (the built-in ones are); outputs emitted before
  suspending are discarded.
- Webhook test URLs for drafts are not provided; a draft is tested with a
  manual run that names the webhook trigger and passes a sample payload.

## Alternatives considered

- **Activation by publishing** (no switch): fewer steps, but publishing a fix
  to a paused workflow would turn its triggers on. Rejected.
- **Pin triggers to the version that was active when they were registered:**
  rollbacks would need a re-activation. Rejected.
- **Leader-elected scheduler** (advisory lock): one scheduler at a time is
  simpler to reason about, but `SKIP LOCKED` row claims need no failover
  logic and spread load. Rejected.
- **Execution-level wait state** (suspend the whole execution): parallel
  branches would stop too. Waiting is per node run.
- **New methods on `sdk.Input`/`sdk.Output`:** cleaner call sites, but breaks
  every implementation outside this repository. Optional interfaces instead.
