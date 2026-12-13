---
title: nodes/util module
status: current
summary: Utility nodes (slice 2c) — Date & Time, Extract from File and Convert to File (CSV, JSON, XML, text), Crypto (hash, HMAC, UUID, random bytes), Compression (gzip, zip) — and the hmacSecret credential type.
related_code:
  - internal/nodes/util
---

# nodes/util

## Responsibility

Built-in nodes that transform data without talking to the outside world
([SPEC §4.3](../../SPEC.md), slice 2c). All of them are idempotent and have
one `main` input and output. The file nodes and Compression work on
[binary data](blob.md) (`Item.Binary`) through `sdk.OpenBlob` and
`sdk.PutBlob`. They fail with `sdk.ErrUnsupported` when the engine has no
blob store (`COCON_BLOB_DIR`).

## Key files

Package `cocon.xebi.io/internal/nodes/util`.

- `util.go` — `All()`, `CredentialTypes()` (`hmacSecret`), helpers (`with` keeps the item's binary data, `text` renders values as text).
- `datetime.go` — `util.dateTime@1`.
- `files.go`, `xml.go` — `util.extractFromFile@1`, `util.convertToFile@1` and the XML ↔ JSON mapping.
- `crypto.go` — `util.crypto@1`.
- `compression.go` — `util.compression@1`.
- `util_test.go` — unit tests with `sdktest` (in-memory blobs), including param schemas through the registry.

## Interfaces / contracts

- **`util.dateTime@1`** (perItem): `operation` is one of `format` (default), `add`, `subtract`, `diff` or `startOf`.
  - `value` is the date to work on. It can be RFC 3339 text (also `yyyy-MM-dd[ HH:mm:ss]`), a date value, Unix seconds, or empty or `now`. `inputFormat` gives a pattern to read text with.
  - `timezone` is an IANA zone (default UTC). It is used for reading dates without a zone, for formatting and for `startOf`.
  - `add` and `subtract` take `amount` and `unit`. Years and months are calendar arithmetic: Jan 31 plus one month is Mar 3, as Go's `AddDate` does. Days are calendar days in the zone, so they are DST-safe.
  - `startOf` rounds down to a `unit`. `weeks` start on Monday (ISO).
  - `diff` computes `to − value` in `unit`, as a fraction (default `to`: now).
  - `format` sets the output: `iso` (RFC 3339), `unix`, `unixMs` (numbers), `date` (`yyyy-MM-dd`), or a pattern.
    - Pattern tokens: `yyyy yy MMMM MMM MM M dd d EEEE EEE HH H hh h mm m ss s SSS a ZZ Z z`.
    - Text in `'…'` is written literally.
    - Month and day names are English.
  - The result is written to `field` (default `date`).
- **`util.extractFromFile@1`** (perItem) reads the binary field `binaryField` (default `data`), up to 16 MiB, with any UTF-8 BOM dropped. It reads according to `format`:
  - `csv`: one item per row. With `header` (default true) the first row names the columns; without it the columns are `col1…`. `delimiter` is one character (`\t` for tab). Values stay text.
  - `json`: an array becomes one item per element, and non-objects are written to `field`. An object becomes one item. Any other value goes into `field`. Numbers stay exact.
  - `xml`: one item with the document in `field`, mapped as follows:
    - Attributes become `@name`.
    - Child elements become fields; repeated ones become arrays.
    - Mixed text becomes `#text`.
    - An element with only text becomes a string.
    - The root element is the single key.
  - `text`: the content as a string in `field`.
  - The output items have no binary data.
- **`util.convertToFile@1`** (batch) writes all input items into one file. It emits one item `{fileName, items}` with the file in `binaryField`. The item's lineage points at every input item. The file depends on `format`:
  - `csv`: the columns are the union of the items' fields in order of first appearance; new fields within one item are sorted. Objects and arrays are written as JSON. `header` and `delimiter` work as in Extract.
  - `json`: an indented array.
  - `xml`: elements `rootName` (default `items`) containing `itemName` (default `item`). This is the inverse of the Extract mapping, with fields sorted.
  - `text`: `field` of each item, one per line.
  - `fileName` defaults to `data.csv|json|xml|txt`. The MIME type follows the format.
- **`util.crypto@1`** (perItem) writes its result to `field` (default `hash`). The operation is one of:
  - `hash`: `algorithm` is `md5`, `sha1`, `sha256` (default) or `sha512`. It hashes `value` as text, or the binary field `binaryField` if that is set.
  - `hmac`: the same, keyed with the credential slot `secret`. The credential type is `hmacSecret`, with one field `secret` (secret).
  - `uuid`: a random v4 UUID.
  - `randomBytes`: `length` (1–1024, default 32) bytes from `crypto/rand`.
  - Hashes and random bytes use `encoding` `hex` (default) or `base64`.
- **`util.compression@1`** (perItem) keeps the item's JSON and replaces its binary data with the result. The `operation` and `format` combinations are:
  - `compress` with `gzip`: `binaryField` (default `data`) becomes `outputField` (default `data`), and the file name gets `.gz`.
  - `compress` with `zip`: the comma-separated `binaryField` (default: all binary fields) becomes one archive. Entries are named by base file name, and duplicates become `name_1.ext`.
  - `decompress` with `gzip`: the file name is taken from the gzip header, or else the name without `.gz`.
  - `decompress` with `zip`: each file becomes `<outputField>_0`, `_1`, … (default prefix `file`). Only base names are kept, directories are skipped, and the MIME type is guessed from the extension.

## Gotchas

- **Decompression bombs:** a zip may hold at most 1,000 entries, and one item decompresses to at most 1 GiB in total. The blob store's `COCON_BLOB_MAX_SIZE` still applies to each file. Corrupt or oversized archives fail permanently.
- Zip decompression spools the archive to a temporary file, because zip needs random access. Compression streams through a pipe.
- **CSV injection:** Convert to File prefixes cells that start with `=`, `+`, `-`, `@`, a tab or CR with `'`, unless the cell is a number. This keeps spreadsheets from evaluating them.
- **XML:** the decoder is strict and resolves no external entities. Undefined entities are an error, and nesting is limited to 100 levels. Namespaces are dropped: only local names are kept. Writing XML refuses field names that are not valid XML names.
- MD5 and SHA-1 are offered for checksums and legacy APIs, not for security.
