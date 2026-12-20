---
title: 0051 CLI login — a personal token in a 0600 file
status: current
summary: cocon login exchanges tenant, email and password for a personal API token named after the machine (the login session is revoked at once) and stores it with the server URL in the user config directory, mode 0600; --url/COCON_URL and COCON_TOKEN take precedence, the stored token is only sent to its own server, and a file readable by others is refused. No OS keychain, no device flow in v1.
related_code:
  - internal/cli/login.go
  - internal/cli/client.go
---

# 0051. CLI login — a personal token in a 0600 file

- **Status:** accepted
- **Date:** 2026-12-20

## Context

Remote commands read `COCON_URL` and `COCON_TOKEN`, and getting a
personal token needed `curl` against `/v1/auth/login` and `/v1/me/tokens`
([launch readiness](../reference/launch-readiness.md), engineer story).
Engineers expect `tool login <url>` as with `gh`, `fly` or `vercel`.
cocon has passwords and personal API tokens
([ADR 0019](0019-authentication-and-authorization.md)), but no OAuth2
authorization code or device flow yet (milestone 7).

## Decision

- `cocon login <url>` asks for tenant, email and password (or takes
  flags and `--password-stdin`), logs in, creates a **personal API
  token** named `cocon CLI on <hostname>` (no expiry by default,
  `--expires` to set one), and revokes the login session immediately.
  `--token-stdin` stores an existing personal token (`cct_…`) instead.
- The token, the server URL, the token's ID, tenant and email are
  written to `cocon/config.json` in the OS user config directory
  (`COCON_CONFIG_DIR` overrides it), atomically, file mode **0600** in a
  0700 directory. On load, a file readable by group or others is refused
  (like `ssh` with private keys).
- **Precedence:** `--url`, then `COCON_URL`, then the stored URL;
  `COCON_TOKEN`, then the stored token. The stored token is only used if
  the resolved URL is the stored server (normalized scheme, host and
  path): pointing `--url` elsewhere never leaks it.
- Logging in again revokes the replaced token on the server;
  `cocon logout` revokes the stored token and deletes the file.
- One server at a time. The URL is normalized (`https://` assumed
  without a scheme).

## Consequences

- Engineers log in once and every remote command works without
  environment variables; CI keeps using `COCON_URL`/`COCON_TOKEN`, which
  still win.
- Every machine has its own named token, visible and revocable in
  `/v1/me/tokens`.
- The token is as safe as the user's home directory: readable by the
  user's own processes, like `gh`'s and `kubectl`'s files. Full-disk
  encryption and `--expires` are the mitigations; a keychain backend can
  be added later without changing the file format's role as fallback.
- People with several servers switch with `cocon login` (or env
  variables); named contexts can come later.
- SSO users cannot log in with a password; they paste a token with
  `--token-stdin` until the authorization code flow exists.

## Alternatives considered

- **OS keychain (macOS Keychain, Secret Service, Windows Credential
  Manager):** better at rest, but needs cgo or D-Bus on Linux, fails on
  headless machines and in containers, and complicates the static
  cross-compiled binary (ADR 0050). Possible later as an option.
- **Storing the session token (24 h):** daily re-login, and sessions are
  meant for browsers.
- **Device authorization flow:** the right long-term answer with OAuth2
  (milestone 7); it needs server work that is not built.
- **Multiple named contexts now:** not needed for the 4-step engineer
  story; the file format can grow a map later.
