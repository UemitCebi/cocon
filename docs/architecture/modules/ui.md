---
title: ui module
status: current
summary: The minimal review view (ADR 0033) — a static app embedded in the binary and served at /ui/ (index.html, app.css, plain JavaScript modules, no build step) that logs in through the API and shows approvals with diffs and decisions, workflows with state and executions with node outputs, and the audit log; strict CSP, DOM built from text only.
related_code:
  - internal/ui
---

# ui

## Responsibility

Lets people review and decide what agents ask for, and see what workflows
did, in a browser ([ADR 0033](../../decisions/0033-review-view.md)). It has no
server logic: the app calls the public `/v1` API with the person's session
token, so permissions, auditing and approval rules are the API's. The
SvelteKit UI of slice 5 replaces or absorbs it.

## Key files

Package `cocon.xebi.io/internal/ui`.

- `ui.go` — `Handler` (serves the embedded files below `Prefix` `/ui/`, `index.html` for `/ui/`, 404 for anything else, with `CSP`, `nosniff`, `no-referrer`, `no-cache`), `Redirect` (`/` and `/ui` → `/ui/`). Mounted by the [api](api.md) server when auth is configured.
- `static/index.html`, `static/app.css` (light and dark), `static/icon.svg`.
- `static/app.js` — the app: API client (bearer token from `sessionStorage`; 401 → login), `h`/`fill` DOM helpers (text only), hash router, pages:
  - `#/login`;
  - `#/p/{project}/approvals[/{status}]` (pending refreshed every 15 s), `#/a/{approval}`: requester (agent token name), changes (publish: the evidence (traces and fixture results, [ADR 0045](../../decisions/0045-crystallization.md)) and the published version → draft diff with stale warnings; deploy: plan and current export → requested diffs; run: input), approve/reject with comment, result;
  - `#/p/{project}/workflows`, `#/w/{workflow}[/{cursor}]` (the agent task, a notice with a clear button while it is flagged as regressed, state, executions; an Activate/Deactivate button, disabled until a version is published, showing a link when a policy holds the change for approval), `#/e/{execution}` (status, error, saved state, node runs; a node's output on click);
  - `#/p/{project}/audit[/{via}[/{cursor}]]`.
- `static/diff.js` — `lineDiff` (LCS on the changed middle, removals before additions, full replace above 4M cells), `hunks` (context lines, skipped runs), `changed`.
- `static/format.js` — `stable`/`pretty` (key-sorted JSON), `shortId`, `when`, `ago`.
- `ui_test.go` — `TestServe` (types, headers, 404s, redirect), `TestNoHTMLSinks` (no `innerHTML`, `eval` and similar in the app).
- `jstest/ui.test.mjs` — `node --test` for `diff.js` and `format.js` (CI job `ui`, `task test:ui`).

## Interfaces / contracts

- Only files listed in the `//go:embed` line are served; a new file must be added there and to `contentTypes`.
- The app never assigns HTML strings; data from workflows, agents and external systems is shown as text. Keep `TestNoHTMLSinks` passing.
- The CSP allows only same-origin scripts, styles, images and API calls: no inline scripts or styles, no external resources.

## Gotchas

- Pages are checked by hand against a running server (headless Chrome over the DevTools protocol worked well); there is no browser test in CI.
- Diffs compare key-sorted JSON: publish diffs use stored (resolved) definitions, deploy diffs the export (portable) form, so both sides of each diff use the same form.
