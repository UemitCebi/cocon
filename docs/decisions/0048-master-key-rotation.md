---
title: 0048 Master key rotation with a previous key
status: current
summary: The credential master key is rotated by re-wrapping tenant keys (not credentials); during the switch every process reads both the new key and COCON_MASTER_KEY_PREVIOUS, so credentials keep working; `cocon admin rotate-master-key` is idempotent and per tenant.
related_code:
  - internal/credential/vault.go
  - internal/cli/admin.go
  - internal/config/config.go
  - deploy/compose/rotate-master-key.sh
---

# 0048. Master key rotation with a previous key

- **Status:** accepted
- **Date:** 2026-12-20

## Context

ADR 0018 wraps each tenant key with the installation master key and stores
the master key's ID next to the wrapped key, so a wrong key fails loudly. It
left rotation for later. Operators need it before a launch: a key that
leaked, a departing admin, or a policy that demands yearly rotation would
otherwise mean losing every stored credential (launch-readiness finding 3).

Rotation has to work with several processes (api, workers, scheduler) that
read the key once at start, and must not turn credentials off while it runs.

## Decision

- **Re-wrap, don't re-encrypt.** Rotation unwraps each tenant key with the
  old master key and wraps it with the new one. Tenant keys, data keys and
  credential rows are unchanged; the work is one small row per tenant.
- **A previous key during the switch.** `COCON_MASTER_KEY_PREVIOUS` (or
  `_FILE`; an empty file means unset) names the key being rotated away
  from. The vault opens a tenant key with whichever configured key its
  `master_key_id` names; new tenant keys always use `COCON_MASTER_KEY`.
  Configuration refuses a previous key without a current one or equal to it.
- **Procedure:** (1) new key as `COCON_MASTER_KEY`, old as
  `COCON_MASTER_KEY_PREVIOUS`, restart every process; (2) `cocon admin
  rotate-master-key`; (3) remove the previous key, restart. The Compose
  bundle wraps this in `rotate-master-key.sh`.
- **The command** lists tenants, then per tenant (its own transaction,
  `SELECT … FOR UPDATE`) re-wraps a key on the previous master key and
  skips one already on the current key. It is idempotent, so an interrupted
  run is simply repeated. A key wrapped by neither key is reported (after all
  other tenants) and the command fails; without a previous key it only
  checks that every tenant key is on the current one.
- No schema change: `tenant_keys` keeps one row per tenant; rotating tenant
  keys themselves (the "status column" the migration 00003 comment
  anticipated) remains a separate, later feature.

## Consequences

- Credentials stay usable during rotation; it costs two rolling restarts.
- Backups taken before a rotation hold tenant keys wrapped by the old key:
  restoring one needs that key (as `COCON_MASTER_KEY`, or as previous key
  followed by another rotation). The bundle script keeps the old key as
  `secrets/master_key.<time>.old`, and the guide says to keep it as long as
  those backups.
- During step 1's rolling restart, a process still on the old key alone
  cannot read a tenant key that a restarted process created for a tenant's
  very first credential. The window is seconds and fails loudly; the next
  restart closes it.
- A leaked master key together with a database dump taken before the
  rotation still reveals that dump's credentials; rotation protects later
  data. Rotating the credentials themselves remains the answer to a leak.

## Alternatives considered

- **Old and new key as command flags, then swap and restart** — simpler,
  but every running process fails to open any tenant key from the moment
  the command commits until it restarts.
- **Re-encrypt every credential** — touches every row, slower, and buys
  nothing: the master key only ever protects tenant keys.
- **Re-wrap lazily on first use** — leaves old-key rows around
  indefinitely, so the old key could never be retired with certainty.
