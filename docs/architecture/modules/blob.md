---
title: blob module
status: current
summary: Blob backends for binary data — a Backend interface with a filesystem ({root}/{tenant}/{aa}/{hash}) and an S3 implementation ({prefix}{tenant}/{aa}/{hash}); content-addressed per tenant, staged to a temporary file while hashing, size-limited; no database knowledge.
related_code:
  - internal/blob
  - internal/s3
---

# blob

## Responsibility

Holds the bytes of binary data ([ADR 0024](../../decisions/0024-workflow-plumbing.md)).
The store keeps the `blobs` table in step with it, serializes writers with
garbage collection and checks tenant access; this package only reads and
writes the bytes, in a directory (`FS`) or an S3 bucket (`S3`,
[ADR 0038](../../decisions/0038-s3-blob-backend.md)).

## Key files

Package `cocon.xebi.io/internal/blob`.

- `blob.go` — `Backend` (`Stage(r)`, `Open(ctx, tenant, id)` with `ErrNotFound`, `Remove(ctx, tenant, id)` where missing is fine), `Staged{ID, Size}` with `Commit(ctx, tenant)` and `Discard`, the shared staging (temporary file, SHA-256, `maxSize` with `ErrTooLarge`), `ValidID`.
- `fs.go` — `NewFS(root, maxSize)`: stages in `{root}/tmp`, commit renames to `{root}/{tenant}/{aa}/{hex}`.
- `s3.go` — `NewS3(client, bucket, prefix, tmpDir, maxSize)` on the `internal/s3` client: stages in `tmpDir` (default the system's), commit sends `HEAD` and uploads to `{prefix}{tenant}/{aa}/{hex}` unless the object exists; `Check(ctx)` lists one key (startup check).
- `blob_test.go` — the same round trip, tenant separation, invalid IDs, size limit and remove for both backends (S3 against `s3test`), plus the S3 key layout and repeated commits.

## Interfaces / contracts

- IDs are `sha256:<64 hex>` of the content; the same content of two tenants is two files.
- `Open` and `Remove` reject IDs that are not of that form, so no path can be built from user input.

## Gotchas

- `{root}/tmp` must be on the same filesystem as the blobs (rename).
- With `FS`, workers and API processes must share the directory (a volume, or a shared filesystem when they run on several hosts); with `S3` they share the bucket.
- `S3` needs local disk for temporary files (`TMPDIR`) up to the maximum size per concurrent write. Its traffic is the server's own and does not go through the network guard.
- A crash between staging and the database row leaves a temporary file or, rarely, a file or object without a row; neither is visible, and temporary files can be cleaned when no process runs.
