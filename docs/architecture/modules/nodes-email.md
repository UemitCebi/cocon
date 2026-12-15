---
title: nodes/email module
status: current
summary: Send Email node (email.send@1) over SMTP — text and/or HTML, attachments from binary data, STARTTLS or implicit TLS, PLAIN/LOGIN — the smtp credential type, and the emailtest SMTP server for tests (ADR 0036).
related_code:
  - internal/nodes/email
---

# nodes/email

## Responsibility

The `email.send@1` node and the `smtp` credential type
([ADR 0036](../../decisions/0036-email-send.md)). Connections use the
[netguard](netguard.md) dialer, so relays on private networks need
`COCON_HTTP_ALLOWED_CIDRS`.

## Key files

Package `cocon.xebi.io/internal/nodes/email`.

- `email.go` — `Node` (`New(policy, Options{RootCAs, Helo, Now})`), `Describe`, per-item execution (params, recipients, attachments via `sdk.OpenBlob`), `CredentialType`.
- `message.go` — address parsing (string, comma list, array; no line breaks), MIME rendering (encoded headers, quoted-printable, alternative/mixed, base64 attachments), stable `Message-ID` from the idempotency key.
- `smtp.go` — `accountOf` (credential, default ports), `send` (dial through netguard, implicit TLS or STARTTLS with verified certificates, PLAIN/LOGIN, MAIL/RCPT/DATA), `classify` (4xx retryable, 5xx permanent; lost connection after the data permanent).
- `emailtest/server.go` — `NewServer(t, configure)`: SMTP on 127.0.0.1 with a self-signed certificate (`Roots`), STARTTLS or `Implicit`, `Mechs`, `RcptCode`, `DataCode`, `Drop`; `Messages()` returns accepted messages with their session.
- `email_test.go` — message content and headers, attachments, Bcc, stable Message-ID, implicit TLS + LOGIN, no TLS to a local relay, every error class, untrusted certificate.

## Interfaces / contracts

- Params: `to` (required), `cc`, `bcc`, `replyTo`, `from`, `subject` (required), `text` and/or `html` (one required), `attachments` (binary data names). At most 100 recipients, 25 MiB per message. Output per item: `{messageId, accepted}`. Mode `perItem`, category `action` (fixtures pin it), not idempotent.
- Credential `smtp`: `host`, `port`, `tls` (`starttls`|`implicit`|`none`), `user`, `password` (secret), `from`.

## Gotchas

- `starttls` never falls back to plain text; a server without STARTTLS fails with a hint to set `tls`.
- A password is only sent over TLS or to loopback.
- `TestSendEmailNode` (`internal/api`) is the end-to-end reference: a CSV built by `util.convertToFile` is mailed through `emailtest`.
