---
title: 0044 Binary data in the Code node
status: current
summary: The Code node shows each item's binary data as item.binary (name → {id, fileName, mimeType, size}). readBinary "text" or "base64" preloads the content as data before the VM starts (at most 8 MiB per invocation), so the sandbox keeps no host functions (ADR 0015). Returned items pass on input files by id and may rename them or change fileName and mimeType; code cannot create files (util.convertToFile does). Items returned without binary have none.
---

# 0044. Binary data in the Code node

- **Status:** accepted
- **Date:** 2026-12-18

## Context

The Code node saw only `items[].json`. In the 4d agent session (SPEC §4.5)
the agent wanted to parse and validate a mail attachment in one Code node
and could not: the file never reached the VM. ENGINE.md §7.2 already shows
`items = [{ json, binary }]` as the intended contract. The sandbox has no
host functions ([ADR 0015](0015-code-node-modernc-quickjs.md)): no
network, files or module loading, and that should stay so.

## Decision

- **Metadata always.** An item with binary data has
  `binary: {<name>: {id, fileName, mimeType, size}}` in user code, in batch
  and perItem mode.
- **Content on request.** The node parameter `readBinary` (`text` or
  `base64`) makes the node read every file of its input from the blob store
  before the VM starts and put it into `data`. `text` requires UTF-8 (other
  bytes are an error that suggests `base64`). One invocation loads at most
  8 MiB; more is a permanent error that points to `util.extractFromFile`.
  The limit keeps content (twice over: a JSON literal, then a JS string)
  well inside the VM's 64 MB heap.
- **Passing files on.** A returned item may carry `binary`. Each entry must
  name a file of the node's input by `id`; it may use another name and
  change `fileName` and `mimeType`. `data` is ignored. An unknown `id` is a
  permanent error: code cannot create files or point at other blobs. Items
  returned without `binary` have none, as before.
- The node keeps version 1: the parameter is optional, and code written
  before sees only an extra field.

## Consequences

- Attachments and downloads can be parsed and checked in code (fixed-width
  formats, custom validation), and fixtures cover it
  ([ADR 0042](0042-binary-data-in-fixtures.md)).
- Loading happens before the code runs, so all files are read even if the
  code uses only some. Workflows with large files should split first
  (Split Out with `binaryFromField`, [ADR 0043](0043-split-out-binary.md)) or
  use `util.extractFromFile`.
- `return items` in batch mode now keeps the files, which earlier code
  silently dropped.
- Creating files from code (for example a generated report) still needs
  `util.convertToFile` after the Code node.

## Alternatives considered

- **A host function (`$binary.read(name)`):** lazy and cheaper for large
  inputs, but it adds the first host function to the sandbox, which
  ADR 0015 avoided on purpose. Preloading on request keeps the VM closed.
- **Always load content:** costs memory and blob reads for every Code node
  run that never touches files.
- **Writing files from code (`data` on output):** useful, but a second
  decision (size limits, MIME types, how agents test it); it waits until a
  session needs it.
