---
title: nodes/drivenode module
status: current
summary: Microsoft Drive lists and transfers OneDrive and SharePoint files using a delegated Graph credential and the blob store.
related_code:
  - internal/nodes/drivenode
---

# Microsoft Drive

`microsoft.drive@1` runs once per input with an [OAuth2 grant](../../guides/oauth2.md)
in `auth`, an explicit `driveId` and an `itemId`. Each item has a two-minute
deadline. The node is non-idempotent.

| Operation | Item | Result |
|---|---|---|
| list | Folder | One item per child, up to 100 same-origin pages and 50,000 entries. Repeated links and excess pages fail. |
| getMetadata | File or folder | One item with id, name, size, mimeType and isFolder. All operations use this projection. |
| download | File | Metadata plus binary data in `binaryField` (default `data`). |
| upload | Parent folder | Creates or replaces `fileName`, defaulting to the input binary file name. Returns saved metadata. |

[ADR 0055](../../decisions/0055-drive-downloads.md) describes the two
requests for a download. The netguard client is injected at registration.
HTTP 408, 429 and server failures are retryable under workflow policy.
Transfers are buffered up to 16 MiB. The
[example](../../../examples/microsoft/README.md) tests CSV extraction.
