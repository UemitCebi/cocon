---
title: 0043 Split Out keeps binary data
status: current
summary: core.splitOut@1 emits each element with the binary data of the item it came from. The optional binaryFromField names an element field that holds one of the item's binary data names (field for imap.read attachments); each item then carries only that file, as data, so util.extractFromFile works per file with its defaults. An unknown name is a permanent error. Same node version; earlier, items lost their binary data.
---

# 0043. Split Out keeps binary data

- **Status:** accepted
- **Date:** 2026-12-18

## Context

In the 4d agent session (SPEC §4.5) the agent wanted to process each mail
attachment on its own. `imap.read@1` emits one item per message with
`attachments: [{field, fileName, contentType, size}]` and the files as
binary data `attachment0`, `attachment1`, …. Splitting `attachments` with
`core.splitOut@1` gave items without any binary data, so nothing after it
could read the files, and the agent fell back to a Loop.

## Decision

- **Split Out keeps binary data.** Every item it emits carries the binary
  data of the input item it was split from. Like Set and Merge,
  it no longer drops files.
- **`binaryFromField` picks one file per item.** It names a field of each
  element whose value is the name of one of the item's binary data. The
  emitted item then carries only that file, renamed to `data`, the default
  `binaryField` of `util.extractFromFile`, `s3.object` and `sftp.file`.
  For `imap.read`: `{"field": "attachments", "binaryFromField": "field"}`.
- A name that the item does not have is a permanent error that names the
  element (`attachments[2].field: the item has no binary data "x"`), so it
  can go to the error output.
- The node keeps version 1: the change only adds data that was lost before,
  and the new parameter is optional.

## Consequences

- Attachment-per-item workflows need no Loop or Code node, and fixtures
  ([ADR 0042](0042-binary-data-in-fixtures.md)) cover them end to end.
- Items after a plain Split Out are larger in storage only by references:
  blobs are shared, not copied.
- Published workflows that split items with binary data now pass the files
  on. Nodes downstream read binary data only when told which name to use,
  so this changes no output except the references.

## Alternatives considered

- **Keep dropping binary data and point to Loop:** that is what the agent
  did; it works, but it is more nodes for a common pattern.
- **A new `core.splitOut@2`:** nothing that worked before behaves
  differently, so a new version would only add choice.
- **Matching files by position (element i gets the i-th file):** fragile;
  binary data has names, not an order, and `imap.read` already writes the
  name into each element.
