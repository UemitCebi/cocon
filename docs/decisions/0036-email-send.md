---
title: 0036 Sending email over SMTP
status: current
summary: "The node email.send@1 sends one message per item over SMTP with an smtp credential (host, port, TLS mode starttls/implicit/none, user, password, default sender): plain text and/or HTML, binary data as attachments, encoded headers, a Message-ID derived from the run's idempotency key. Connections go through the network guard and verify certificates; passwords never travel without TLS except to loopback; PLAIN or LOGIN authentication. Failures before the message is handed over are retryable for 4xx replies and network errors and permanent for 5xx; a connection lost after the data was sent is permanent, because the message may have been delivered and a retry could send it twice. Fixtures must pin the node."
---

# 0036. Sending email over SMTP

- **Status:** accepted
- **Date:** 2026-12-15

## Context

Reports and alerts are the most common follow-up of a sync: "mail the CSV
to finance every morning". SMTP is the one protocol every mail provider
offers (Microsoft 365, Google Workspace, Amazon SES, Postmark, a company
relay). This is the second connector after the slice 4 MVP (SPEC §4.5, 4d).

The hard part is not sending but not sending twice: SMTP has no idempotency
key, and a retry after an ambiguous failure duplicates the email.

## Decision

- **Node `email.send@1`**, per item: `to`, `cc`, `bcc`, `replyTo` (an
  address, a comma-separated list or an array), `from` (default: the
  credential's `from`), `subject`, `text` and/or `html`, `attachments`
  (names of the item's binary data). At most 100 recipients and 25 MiB per
  message. Output: `{messageId, accepted}`.
- **Message format:** headers encoded (non-ASCII names and subjects),
  quoted-printable bodies, `multipart/alternative` for text plus HTML,
  `multipart/mixed` with base64 attachments. Line breaks in the subject or
  addresses are refused (header injection). `Bcc` is never written into the
  headers. The `Message-ID` is derived from the run's idempotency key and the
  item index, so a repeated send of the same item carries the same ID and
  receivers can spot it.
- **Credential `smtp`:** `host`, `port` (default 587, 465 for implicit TLS,
  25 without TLS), `tls` (`starttls` default, `implicit`, `none`), `user`,
  `password` (secret), `from`. `starttls` fails if the server does not offer
  it (no silent downgrade). Certificates are verified. A password is never
  sent without TLS, except to loopback. Authentication uses PLAIN, or LOGIN
  when the server offers only that (Microsoft 365).
- **Network:** connections use the netguard dialer, like Postgres; a relay on
  a private network needs `COCON_HTTP_ALLOWED_CIDRS`.
- **Errors and retries:** before the message is handed over, SMTP 4xx
  replies (greylisting, busy mailbox) and network errors are retryable, 5xx
  replies (unknown recipient, rejected sender) permanent. Once the data has
  been sent, a reply decides as above, but a lost connection is permanent:
  the message may have been delivered. The node is not idempotent, so a
  crash is reported as interrupted, never repeated automatically.
- **Tests:** category `action`, so fixtures must pin it or list it in `live`.
  `internal/nodes/email/emailtest` is a small SMTP server (STARTTLS,
  implicit TLS, PLAIN, LOGIN, injectable replies) for tests.

## Consequences

- Workflows can mail reports and alerts through the tenant's own provider.
- Not yet: OAuth2 (XOAUTH2) for Microsoft 365 and Google, which belongs to
  the authorization-code flow of slice 5; DKIM signing (the provider does
  it); inline images; reading mail (the IMAP trigger comes later in 4d).
