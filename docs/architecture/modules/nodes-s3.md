---
title: nodes/s3node and s3 modules
status: current
summary: Minimal S3 client (internal/s3, SigV4, put/get/head/delete/list, AWS and S3-compatible endpoints), the s3test helper (Versity S3 Gateway in a container), and the S3 node s3.object@1 (upload, download, list, delete) with the s3 credential type (ADR 0037).
related_code:
  - internal/s3
  - internal/nodes/s3node
---

# nodes/s3node and s3

## Responsibility

`internal/s3` is a small S3 client shared by the node and, next, by binary
data storage. `internal/nodes/s3node` holds the `s3.object@1` node and the
`s3` credential type ([ADR 0037](../../decisions/0037-s3.md)). The node's
HTTP client is a [netguard](netguard.md) client.

## Key files

- `internal/s3/s3.go` — `Config{AccessKeyID, SecretAccessKey, SessionToken, Region, Endpoint}`, `New(cfg, httpClient)`; `Put` (streamed, `UNSIGNED-PAYLOAD`), `Get`, `Head`, `Delete`, `List(bucket, prefix, token, maxKeys)`, `CreateBucket`; `Error{Status, Code, Message}` with `Retryable()`, `IsNotFound`; SigV4 signing and URI encoding; virtual-hosted URLs on AWS, path-style on custom endpoints and for bucket names with dots.
- `internal/s3/s3test/s3test.go` — `Start(t, buckets...)`: the Versity S3 Gateway (`versity/versitygw`, POSIX backend, strict SigV4) in a container; returns the `Config`. MinIO no longer publishes images, so CI cannot pull it.
- `internal/s3/sign_test.go` — the signer against AWS's documented example; URI encoding.
- `internal/s3/s3_test.go` — round trip against the s3test server: awkward keys, empty object, paging, not-found, wrong secret.
- `internal/nodes/s3node/s3node.go` — `New(httpClient)`, `Describe`, `ValidateParams`, per-item `upload`/`download`/`list`/`delete`, `classify`, `CredentialType`.
- `internal/nodes/s3node/s3node_test.go` — every operation against the s3test server, error classes, the network guard.

## Interfaces / contracts

- Params: `operation` (`upload`|`download`|`list`|`delete`), `bucket` (required), `key`, `prefix`, `maxKeys` (default 1000, at most 50,000), `binaryField` (default `data`), `contentType`. Mode `perItem`, category `action` (fixtures pin it), idempotent.
- Outputs: upload `{bucket, key, size, etag}`; download the same plus `lastModified`, `contentType` and the binary data; list one item per object; delete `{bucket, key, deleted}`.
- Credential `s3`: `accessKeyId`, `secretAccessKey` (secret), `sessionToken` (secret), `region`, `endpoint`.
- Error codes: `s3_<S3 code>` (e.g. `s3_NoSuchKey`), or `s3_<status>` when the response has no body.

## Gotchas

- `Head` responses have no body, so a missing object is `NotFound` from the status alone.
- An upload's `key` defaults to the binary data's file name; without one the node fails.
- The client also backs the S3 blob backend (`blob.S3`, [ADR 0038](../../decisions/0038-s3-blob-backend.md)); there it gets a plain HTTP client, not the network guard.
- `TestS3Node` (`internal/api`) is the end-to-end reference: a CSV from `util.convertToFile` is uploaded to the s3test server, listed, downloaded and parsed again.
