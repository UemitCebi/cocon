---
title: 0042 Binary data in fixtures
status: current
summary: Fixture items carry binary data in a reserved "$binary" field (name → {text | base64, fileName, mimeType}). Pinned items' content is stored through the blob store when test.pinned@1 runs (at most 1 MiB per fixture); expected items with "$binary" assert names, fileName, mimeType, size and content (hashed and compared with the content-addressed blob ID); items without it ignore binary data, so existing fixtures keep passing. Trigger input cannot carry binary data. Extends ADR 0028.
---

# 0042. Binary data in fixtures

- **Status:** accepted
- **Date:** 2026-12-18

## Context

[ADR 0028](0028-test-fixtures.md) left binary data out of fixtures: pinned
items were JSON only, and assertions compared JSON only. The 4d agent
session (SPEC §4.5) built a workflow that reads mail with a CSV attachment,
archives the file and parses it. The agent could pin `imap.read`, but not
the attachment, so the parsing path had no test. Every workflow that
handles files (IMAP, S3, SFTP, HTTP downloads) has the same gap, and
fixtures are how agents show that their work runs before a person
approves it.

## Decision

**A reserved item field, `$binary`**, carries binary data in fixtures:

```json
"pin": {"read": {"main": [{
  "subject": "Invoice A-1001",
  "$binary": {"attachment0": {"text": "no,amount\n1,9.50\n", "fileName": "a.csv", "mimeType": "text/csv"}}
}]}}
```

- The value maps binary data names to `{text | base64, fileName, mimeType}`.
  `text` is UTF-8 content; `base64` is standard base64 for other files.
- **Pinning:** `test.pinned@1` removes `$binary` from the item, stores each
  entry through `sdk.PutBlob` when it runs, and emits the references as the
  item's binary data. Blobs are content-addressed per tenant, so repeated
  runs (loops, reruns) store nothing new. A fixture may pin at most 1 MiB
  of binary data: the bytes travel inside the test copy of the workflow
  (a saved version of the scratch workflow).
- **Assertions:** observed items show their binary data as `$binary`
  (name → `{id, size, fileName, mimeType}`). An expected item compares
  binary data only if it has `$binary`:
  - `exact` needs the same names, `subset` only the listed ones;
  - per name, only the fields given are checked: `fileName`, `mimeType`,
    `size`, and the content (`text` or `base64`), which is hashed and
    compared with the content-addressed blob ID, so checking needs no blob
    reads.
- Expected items without `$binary` ignore binary data, so every existing
  fixture keeps its meaning.
- **Trigger input** cannot carry `$binary` and is refused with a message:
  triggers are fed, not pinned, and the start path would need its own blob
  handling. Pinning the node that reads the file covers the cases seen so
  far.
- Recording (`GET /v1/executions/{id}/fixture`) still leaves binary data out
  and warns about it.

## Consequences

- Agents can test file workflows end to end: pin the node that fetches the
  file with a small sample, let extraction and transforms run, and assert
  on the parsed items.
- `$binary` is a reserved field name in fixtures. A node whose JSON output
  has a field of that name cannot be pinned or asserted on that field.
- A pinned node with binary data needs a blob store; without one the test
  run fails with the store's error.
- Large samples do not fit (1 MiB). Fixtures should use small, synthetic
  files anyway: they are committed to repositories.

## Alternatives considered

- **Items in the stored form (`{"json": …, "binary": …}`):** ambiguous with
  plain items that have a `json` field, and it would change the format of
  every existing pin.
- **Files next to the fixture (`tests/<key>/files/…`):** natural in a
  repository, but agents send fixtures over MCP as JSON, and the API would
  need a second upload path. Inline content works for both; a file
  reference can be added later in the CLI, which would inline it.
- **Uploading blobs first and pinning their IDs:** an extra API and tenant
  checks, and fixtures would not be self-contained.
- **Comparing content by reading blobs during the check:** the content
  hash already identifies the bytes, so the check stays pure.
