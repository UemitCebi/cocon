---
title: netguard module
status: current
summary: Guarded HTTP client for node traffic — blocks internal and special-purpose IP ranges at dial time (DNS rebinding safe), configurable allow-list, redirect checks.
related_code:
  - internal/netguard
---

# netguard

## Responsibility

The only HTTP client nodes may use for outbound requests
([ADR 0018](../../decisions/0018-credentials-and-outbound-http.md)).

## Key files

Package `cocon.xebi.io/internal/netguard`.

- `netguard.go` — `Policy` (`Check`, `Dialer` for non-HTTP protocols such as Postgres), `ParseCIDRs`, `NewClient`, `ErrBlocked`, `IsBlocked`.

## Interfaces / contracts

- Blocked by default: loopback, private (RFC 1918, ULA), link-local (incl. 169.254.169.254), unspecified, multicast, CGNAT 100.64/10, documentation/benchmark/reserved ranges; IPv4-mapped and NAT64 addresses are checked by their IPv4 part.
- `Policy.Allowed` (from `COCON_HTTP_ALLOWED_CIDRS`) overrides the deny rules for the listed ranges.
- The check runs in `net.Dialer.Control` on the resolved IP of each connection; redirects (max 10, http/https) are dialed and checked again.
- Errors wrap `ErrBlocked` and name the reason and the setting to change.

## Gotchas

- `HTTP(S)_PROXY` is ignored on purpose.
- Tests that call `httptest` servers must allow `127.0.0.0/8`.
