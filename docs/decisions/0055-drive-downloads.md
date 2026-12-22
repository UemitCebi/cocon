---
title: 0055 Microsoft Drive downloads
status: current
summary: Resolve temporary download URLs in Graph metadata and fetch bytes separately over guarded HTTPS without OAuth headers.
---

# 0055. Microsoft Drive downloads

- **Status:** accepted
- **Date:** 2026-12-22

## Context

[Graph content downloads](https://learn.microsoft.com/en-us/graph/api/driveitem-get-content)
redirect to a temporary URL that grants access by itself. The redirect
can leave the origin bound to the delegated grant in
[ADR 0053](0053-oauth2-authorization-code.md).

## Decision

Use the built-in Go node for OneDrive and SharePoint document libraries.
Request the download URL explicitly in item metadata. Make a separate
HTTPS GET with a fresh request and no bearer token. Use netguard for
both requests, disable redirects on both and reject URL user information.
Accept the temporary destination only from the fixed Graph API. Keep
pagination on the Graph origin. Project metadata onto a small set of
fields across all operations, including uploads. Discard provider error
bodies and transport error details that can contain URLs.

Bound each response and upload to 16 MiB, consistent with the file
utilities. Use the existing tenant blob store. Mark the node non-idempotent
because a repeated write can create another version or replace newer data.

## Consequences

The worker must reach the file host over HTTPS. Downloads cost two requests.
A retry resolves a new link. Files above the limit need a future streaming
or upload-session design. Operators see status codes with limited diagnostics.

## Alternatives considered

Automatic redirects would weaken the resource policy. Passing the link
through an HTTP node would put a capability into persisted execution data.
