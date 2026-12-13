---
title: blob module
status: current
summary: Filesystem blob backend for binary data — content-addressed per tenant ({root}/{tenant}/{aa}/{hash}), staged to a temporary file while hashing and renamed into place, size-limited; no database knowledge.
related_code:
  - internal/blob
---

# blob

## Responsibility

Holds the bytes of binary data ([ADR 0024](../../decisions/0024-workflow-plumbing.md)).
The store keeps the `blobs` table in step with it, serializes writers with
garbage collection and checks tenant access; this package only reads and
writes files.

## Key files

Package `cocon.xebi.io/internal/blob`.

- `blob.go` — `NewFS(root, maxSize)`, `FS.Stage(r)` (writes to `{root}/tmp`, hashes, enforces `maxSize` with `ErrTooLarge`) returning `Staged{ID, Size}` with `Commit(tenant)` (rename to `{root}/{tenant}/{aa}/{hex}`) and `Discard`, `FS.Open(tenant, id)` (`ErrNotFound`), `FS.Remove(tenant, id)` (missing is fine), `ValidID`.
- `blob_test.go` — round trip, tenant separation, invalid IDs, size limit, remove.

## Interfaces / contracts

- IDs are `sha256:<64 hex>` of the content; the same content of two tenants is two files.
- `Open` and `Remove` reject IDs that are not of that form, so no path can be built from user input.

## Gotchas

- `{root}/tmp` must be on the same filesystem as the blobs (rename).
- Workers and API processes must share the directory (a volume, or a shared filesystem when they run on several hosts); an S3 backend comes later behind the store's methods.
- A crash between staging and the database row leaves a file in `tmp` or, rarely, a file without a row; neither is visible, and `tmp` can be cleaned when no process runs.
