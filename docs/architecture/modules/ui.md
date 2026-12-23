---
title: ui module
status: current
summary: Embedded SvelteKit review UI at /ui/ with project access management, approval evidence, workflow history and execution recovery using the public API.
related_code:
  - internal/ui
  - web
---

# ui

## Responsibility

[ADR 0052](../../decisions/0052-review-ui.md) replaces the minimal view
at `/ui/`. Go serves only files embedded under `internal/ui/dist`. The
preview path redirects here. Old approval, workflow and execution links
resolve the owning project after login. Project routes retain their hashes.
The shell loads identity, tenant and projects from /v1.
The server checks permissions on every request. On 401 the client discards
the matching session and reloads. Only tenant and appearance persist across tabs.

SvelteKit 3 takes its static adapter and `/ui` base path from
`web/vite.config.ts`. The build replaces the runtime announcer's inline
style with the external `sr-only` class to preserve the live region under
the existing content security policy. Recheck that transform when upgrading Kit.

`web/src/routes/+page.svelte` owns the shell. `web/src/lib/api.ts` wraps
the generated schema. `web/embed.mjs` externalizes the static bootstrap.
Go embeds `all:dist` so underscore-prefixed assets ship in every build.
See the [build and test guide](../../guides/development.md#review-ui).

The Content-Security-Policy allows same-origin assets and connections,
forbids framing and native form submissions and permits no inline scripts
or styles. Render agent data only as text. Go tests check serving and
headers. Vitest checks source sinks and diff behavior. Playwright exercises
the embedded production app on Chromium, Firefox and WebKit.

## Approval review

`web/src/lib/Approvals.svelte` lists requests with status and cursor filters.
`Review.svelte` shows server evidence, plans, inputs and credential names.
`Diff.svelte` summarizes node changes and renders a bounded line diff of
key-sorted JSON. A changed draft blocks approval in the UI. The API also
checks pins at decision time. Treat the returned status and replay result
as the outcome, even when the decision endpoint itself returned 200.
`poll.ts` suspends background refresh and backs off after failures.

## Workflow versions, execution recovery and regression flags

`Workflows.svelte` compares two versions or a version and draft, lists publications, state and runs and offers role-dependent actions. `Execution.svelte` polls unfinished runs every two seconds, with outputs fetched per node and scope. `Graph.svelte` uses synthetic IDs and plain text labels. The node list works independently of the graph.

## Project governance

`Access.svelte` handles token scope and policy changes. `Settings.svelte` handles membership, password and regression notifications. `Credentials.svelte` creates and replaces data from write-only form fields. `Audit.svelte` lists events with source and token filters. The shell checks project roles for navigation and the API enforces access.

## OAuth2 consent

`Credentials.svelte` offers [Microsoft Entra presets](../../guides/oauth2.md#microsoft-entra-id-presets)
for the existing delegated credential. A directory GUID supplies both
endpoint paths. The selected permission determines the single Graph scope
alongside `offline_access`. The form submits the standard six fields.
Preset selection and the directory input are local to the form.
Manual setup remains the default, including on replacement.

`Credentials.svelte` displays connection status and the registered
callback URL. It saves only project and credential IDs in the tab.
On the fixed return hash the shell submits the handoff with the original
bearer session. The provider tokens stay on the server. See the
[connection guide](../../guides/oauth2.md).

The [operator test](../../../web/tests/operator.spec.ts) joins project
setup, credential entry, policy, token issuance, approval, execution and
audit in one browser session. Its loopback shop returns 422 for a valid
credential so the test can distinguish an input error from an auth failure.
It checks the HTTP status in the same error detail as the refund reason.
