---
title: 0052 Embedded review UI
status: current
summary: Replace the minimal view in stages with a static SvelteKit application built with pnpm, committed alongside Go and tested against the public API.
---

# 0052. Embedded review UI

- **Status:** accepted
- **Date:** 2026-12-22

## Context

[ADR 0033](0033-review-view.md) gave reviewers a way to decide an agent's
request. The refund demo now shows evidence for promotion and a subsequent
regression, but recovery and access management still require a terminal.
D15 calls for SvelteKit. A released binary, image or Go module must still
work without a JavaScript runtime.

## Decision

Build a static SvelteKit app in `web/` with Svelte 5, TypeScript, Tailwind
and pinned pnpm. Commit the production files in `internal/ui/dist/` and
embed them with Go. CI rebuilds from the lockfile and checks for drift.
Generate types from `api/openapi.yaml` with openapi-typescript and call
only same-origin public /v1 operations through openapi-fetch. Specify new
operations there first. Go remains the sole authorization boundary.

Keep the tab-scoped session bearer, tenant login, server logout and CSP of
0033. Clear identity and project data on logout or expiry. Keep scripts and
styles external. Render untrusted values as text, including errors, diffs
and node labels. Never insert raw HTML. Never read back credential values.
The session remains accessible to script, so test hostile data and CSP in
the production build.

Serve the preview at /ui/next/ alongside /ui/ until it covers the old
routes. Preserve deep links at cutover. Show tenant and project context,
role-aware navigation, system/light/dark preferences and keyboard access.
Target WCAG 2.2 AA. Use visible-tab polling with backoff and immediate
refresh after actions (10 seconds for approvals, 2 for active runs).
Stop at terminal states. Keep comments and expanded evidence intact.

Prioritize approval consequences, agent identity, expiry, server evidence,
changes and replay results for publish, deploy, run and act. Then add
version comparison, publication, rollback, run recovery and regression
management. Offer a read-only graph alongside an accessible list, using
Svelte Flow only if compatible with CSP. Follow with agent access,
policies, credentials, membership, project settings, password and audit.
Authoring, fixtures, bulk deployment and installation operations stay in
the CLI and API. OAuth authorization code gets its own decision.

## Consequences

Generated assets increase diff size. Review source and reproducibility
together. Test pure logic with Vitest, serving with Go, and browser flows
with Playwright against real Postgres and cocon. Inspect pages in both
themes before merge and generate README screenshots from seeded data.

## Alternatives considered

Extending the handwritten DOM would avoid a build but leave complex
forms and concurrent requests without typed components. Building only at
release time breaks go install. SSR adds a second runtime. Cookies require
a new CSRF design. SSE can wait until polling proves insufficient.

## Implementation notes

The approvals preview reads the summary captured when the agent requested
the action. The server remains authoritative for expiry, stale revisions
and replay. The OpenAPI operation for a workflow version is now
`getWorkflowVersion` to distinguish it from the server's `getVersion`.
The URL is unchanged. Review diffs compare resolved definitions for
publication and portable exports for deployment.

The graph uses Svelte Flow with Dagre layout. Browser checks keep CSP enforcement enabled. Capture screenshots in Chromium because Playwright injects a temporary stylesheet for WebKit screenshots.

The agent token secret appears once at issuance, with an MCP configuration that references an environment variable. Credential forms use only the public catalog and never fetch values.

The SvelteKit build now owns /ui/. The old files and temporary navigation
are gone. Bookmarked approval, workflow and execution IDs resolve through
the authenticated API. The preview path redirects to the new root.

The [operator trial](../../web/tests/operator.spec.ts) checks the API
boundary from the user's side. After bootstrap the person uses the UI
throughout. Only the scripted agent makes direct API calls. See the
[milestone 7 assessment](../reference/launch-readiness.md#milestone-7-review-ui-then-oauth2-authorization-code).
