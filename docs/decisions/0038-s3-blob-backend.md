---
title: 0038 S3 as blob backend
status: current
summary: Binary data can live in an S3 bucket instead of a shared directory. The blob package has a Backend interface (Stage, Open, Remove) with the filesystem and S3 implementations; S3 stages to a local temporary file while hashing and uploads under {prefix}{tenant}/{aa}/{hex} on commit, skipping the upload when the object exists. It is configured with COCON_BLOB_S3_* (exclusive with COCON_BLOB_DIR), checked at startup, and its traffic is the server's own, outside the network guard.
---

# 0038. S3 as blob backend

- **Status:** accepted
- **Date:** 2026-12-16

## Context

Binary data (ADR 0024) is stored in `COCON_BLOB_DIR`, which every API and
worker process must share. On one host that is a volume; with workers on
several hosts it needs a shared filesystem, which most small setups do not
have but an S3 bucket (AWS, MinIO, R2, Hetzner, …) they usually do. ADR
0037 brought an S3 client for the S3 node; this is the second use of it
(SPEC §4.5, 4d).

## Decision

- **Backend interface** in `internal/blob`: `Stage(r)`, `Open(ctx, tenant,
  id)`, `Remove(ctx, tenant, id)`; `Staged.Commit(ctx, tenant)`. `FS` keeps
  its behaviour; `S3` is new. The store holds a `blob.Backend` and is
  otherwise unchanged: commit runs while the blob's row is locked, and
  garbage collection removes the object in the transaction that deletes
  the row (ADR 0024), so a writer and the collector never race.
- **Staging:** S3 writes the data to a local temporary file while hashing
  it, as FS does, so the content-addressed key and the size are known
  before the upload and the size limit applies before any upload starts.
  The upload streams the file once (`UNSIGNED-PAYLOAD`).
- **Keys:** `{prefix}{tenant}/{aa}/{hex}`, the same layout as the
  directory. Commit first sends `HEAD`; an existing object (same key,
  same content) is not uploaded again.
- **Configuration:** `COCON_BLOB_S3_BUCKET` selects S3, with
  `COCON_BLOB_S3_PREFIX`, `_ENDPOINT` (S3-compatible services, path-style),
  `_REGION`, `_ACCESS_KEY_ID` and `_SECRET_ACCESS_KEY` (or `_FILE`). It is
  exclusive with `COCON_BLOB_DIR`. `serve` and `run` list one key at
  startup, so a wrong bucket, endpoint or key fails early.
- **No network guard:** the bucket is configured by the operator, not by a
  tenant, so its traffic goes through a plain HTTP client (one-minute
  response header timeout; the request context bounds the rest).

## Consequences

- Workers on several hosts need only Postgres and a bucket.
- An upload runs inside the transaction that holds the blob's row lock, so
  a large upload holds one connection for its duration. Offload and binary
  nodes already run outside the node run's commit transaction, so this
  does not block other node runs.
- Temporary files still need local disk (`TMPDIR`) up to
  `COCON_BLOB_MAX_SIZE` per concurrent write.
- Existing FS data is not migrated; switching a running installation to S3
  means copying `{dir}/{tenant}/…` to `{prefix}{tenant}/…` (same layout).
- S3 errors during a write fail the node that stores the data; there is no
  backend-level retry yet.

## Alternatives considered

- **Multipart streaming without staging:** saves local disk, but the key
  is only known after the upload, which needs a copy or a rename (S3 has
  none) and makes the size limit harder to enforce. Rejected for now.
- **The AWS SDK:** rejected for the same reasons as in ADR 0037.
- **Using `COCON_BLOB_DIR` as staging directory for S3:** two meanings for
  one setting; `TMPDIR` already controls the temporary directory.
