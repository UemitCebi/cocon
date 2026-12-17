---
title: nodes/imapnode module
status: current
summary: The IMAP node imap.read@1 (read messages after a UIDVALIDITY:UID cursor, read-only, attachments as binary data) with the imap credential type (implicit TLS, STARTTLS or none), the netguard dialer, and the imaptest in-process IMAP server (ADR 0041).
related_code:
  - internal/nodes/imapnode
---

# nodes/imapnode

## Responsibility

`internal/nodes/imapnode` holds the `imap.read@1` node and the `imap`
credential type ([ADR 0041](../../decisions/0041-imap.md)). With a schedule,
`core.setState` and `core.dedupe` ([ADR 0040](../../decisions/0040-deduplication.md))
it forms the IMAP polling trigger. It uses `github.com/emersion/go-imap/v2`
(client) and `github.com/emersion/go-message` (MIME, charsets); the TCP
connection comes from the [netguard](netguard.md) dialer.

## Key files

- `imapnode.go` — `New(policy, Options{RootCAs})`, `Describe`, `Execute` (connects once per node run when there are items), `connect` (dial, TLS mode, greeting, login, close on context end), `read` (EXAMINE, UID SEARCH after the cursor or `SINCE`, oldest first up to `maxMessages`, FETCH with `BODY.PEEK[]` streamed), `parseCursor`, `message.parse` (headers, first text/HTML body, attachments to blobs), `classify`, `CredentialType`.
- `imaptest/imaptest.go` — `Start(t)`: go-imap's in-memory server with an implicit-TLS listener and a plain listener offering STARTTLS (certificate for 127.0.0.1, `RootCAs`); `Append(t, mailbox, raw)`, `Recreate(t, mailbox)` (new UIDVALIDITY).
- `imapnode_test.go` — cursor paging, multipart and charset decoding, attachments on and off, read-only, UIDVALIDITY reset, `since`, TLS modes, error codes, the network guard, an untrusted certificate.

## Interfaces / contracts

- Params: `mailbox` (default `INBOX`), `cursor` (`"<uidvalidity>:<uid>"` or null), `since` (date or RFC 3339, used when starting over), `maxMessages` (default 50, at most 500), `attachments` (default true). Mode `perItem`, category `action` (fixtures pin it), idempotent.
- Output per message: `uid`, `uidValidity`, `cursor`, `mailbox`, `messageId`, `subject`, `from`, `to`, `cc`, `replyTo`, `inReplyTo`, `date`, `receivedAt`, `flags`, `seen`, `size`, `text`, `html`, `attachments`; binary data `attachment0`, `attachment1`, ….
- Credential `imap`: `host`, `port`, `tls` (`implicit`|`starttls`|`none`), `user`, `password` (secret).
- Error codes: `imap_auth`, `imap_no_mailbox`, `imap_error`, `imap_tls` (permanent); connection errors retryable.

## Gotchas

- `n:*` in IMAP also matches the last message when none is newer; `read` drops UIDs at or below the cursor.
- The cursor and `since` accept `null`, because `state.<key>` is `null` before the first save.
- Text and HTML bodies are cut at 1 MiB each; unparsable messages yield an item with `parseError` instead of failing the run.
- `TestIMAPTrigger` (`internal/api`) is the end-to-end reference: cursor in state, dedupe on `messageId`, CSV attachments parsed, a UIDVALIDITY reset.
