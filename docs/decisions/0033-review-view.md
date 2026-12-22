---
title: 0033 Minimal review view
status: deprecated
summary: 'A small static web app built into the binary at /ui/ (HTML, CSS and plain JavaScript modules, no build step) lets people review and decide approvals with diffs, read executions with node outputs and workflow state, and read the audit log. It logs in through /v1/auth/login, keeps the session token in sessionStorage and only calls the existing JSON API, so authorization, auditing and approvals work exactly as for the CLI; a strict Content-Security-Policy and DOM building through textContent keep data from becoming code. It is a stopgap: the SvelteKit UI of slice 5 (D15) replaces or absorbs it.'
---

# 0033. Minimal review view

- **Status:** superseded by [ADR 0052](0052-review-ui.md)
- **Date:** 2026-12-14

## Context

Slice 3 built the governance an engineer sets for agents, but a person can
only use it with curl: approvals, executions and the audit log are JSON
behind bearer tokens. The project owner could not *see* the product, and an
approver who has to read raw JSON will approve blindly. Slice 4's MVP
milestone ([SPEC §4.5](../SPEC.md)) needs a person to approve the reference
job in a browser.

The full UI is planned with SvelteKit (D15) in slice 5, together with
crystallization. Pulling all of that forward would delay the MVP by weeks.

## Decision

**A static app on the existing API.** `internal/ui` embeds `index.html`,
`app.css` and plain JavaScript modules and serves them at `GET /ui/`
(`/` redirects there). There is no build step, no npm dependency and no
server-side rendering. The app calls only the public `/v1` API on the same
origin.

**Login and session.** The login form posts to `/v1/auth/login` (tenant,
email, password). The session token lives in `sessionStorage` (gone with the
tab) and is sent as a bearer token; logout calls `/v1/auth/logout`. A 401
returns to the login. No cookies, so no CSRF surface; the API's permissions,
audit log and approval rules apply unchanged.

**Security headers.** Every `/ui/` response sets
`Content-Security-Policy: default-src 'none'; script-src 'self';
style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none';
form-action 'none'; frame-ancestors 'none'`, `X-Content-Type-Options:
nosniff`, `Referrer-Policy: no-referrer` and `Cache-Control: no-cache`.
The JavaScript builds the DOM with `textContent` only; it never assigns
HTML strings. Workflow data, outputs and audit entries come from agents and
external systems and must never become markup.

**Pages (hash routes).**
- **Approvals** per project (pending first, filter by status, refreshed
  every 15 s). The detail shows who asked (agent token name), the action and
  what it changes:
  - *publish:* a diff of the published version against the draft, and a
    warning when the draft changed since the request (approving would fail
    as `approval_stale`);
  - *deploy:* the plan and, per workflow, a diff of the current draft
    (export form) against the requested definition;
  - *run:* the input.

  Approve and reject take an optional comment and show the result.
- **Workflows** of a project, each with its state ([ADR
  0032](0032-sync-primitives.md)) and executions; an **execution** shows
  status, error, saved state and every node run, and loads a node's output
  on demand.
- **Audit log** per project with a `via` filter and paging.

The view is read-only except for approval decisions and activating or
deactivating a published workflow (added after the slice 4 milestone, where
activation was the one step that still needed curl). Everything else
(publishing, credentials, policies) stays with the CLI and API for now.

**Tests.** Go tests check serving and headers. The pure parts (diff, stable
JSON formatting) are JavaScript modules tested with `node --test` in CI; the
pages are checked by hand against a running server.

## Consequences

- People can review and decide approvals, and see what agents and
  workflows did, without new server logic or a second permission model.
- The diff is a line diff of stable, key-sorted JSON: good enough to see
  changed parameters, not a graph view.
- No live updates (polling only), no editing, no canvas.
- Plain JavaScript without types; kept small so replacing it is cheap.

## Alternatives considered

- **SvelteKit now (D15).** The planned UI, but a Node toolchain, a build in
  CI and the image, and much more surface. Deferred to slice 5.
- **Server-rendered Go templates with a session cookie.** Adds cookie
  authentication, CSRF protection and a second rendering path to the API.
  Rejected; the static app reuses the bearer-token API as it is.
- **htmx.** Needs server-rendered fragments, the same cookie and CSRF
  problem, and a vendored dependency. Rejected.
- **Approve in Slack through the notification workflow.** Useful later, but
  it does not show diffs, executions or the audit log.
