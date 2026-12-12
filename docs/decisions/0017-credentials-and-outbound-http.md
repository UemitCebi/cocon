---
title: 0017 Credential encryption and guarded outbound HTTP
status: current
summary: Credentials use three-level envelope encryption (data key → tenant key → master key, AES-256-GCM, bound to tenant/credential/type), are project-scoped and redacted; all node HTTP goes through a client that blocks internal ranges at dial time.
---

# 0017. Credential encryption and guarded outbound HTTP

- **Status:** accepted
- **Date:** 2026-12-12

## Context

Slice 1 adds the HTTP Request node and credentials (SPEC §11). Two risks
dominate in a multi-tenant installation: secrets leaking (database dumps,
logs, execution data, other tenants) and nodes being used to reach internal
services (SSRF: cloud metadata, the database, other containers).

## Decision

**Credentials**
- Envelope encryption with AES-256-GCM (Go standard library): each credential
  is sealed with its own random data key; the data key is wrapped by a
  per-tenant key; the tenant key is wrapped by the installation master key
  (`COCON_MASTER_KEY` or `COCON_MASTER_KEY_FILE`, base64, 32 bytes). KMS/Vault
  can replace the master key later without touching credential rows.
- Associated data binds every ciphertext to its owner: tenant keys to the
  tenant ID, credentials to tenant, credential ID and type. Copying a row into
  another tenant or credential makes it undecryptable.
- The tenant key records the master key's ID (a hash prefix), so a wrong or
  rotated master key fails loudly.
- Credentials belong to a project. A node run may only decrypt credentials of
  its workflow's project (checked in the query), on top of RLS.
- Secret field values are redacted (`[redacted]`, raw and JSON-escaped) from
  persisted errors and outputs of the run that used them.

**Outbound HTTP**
- Nodes use one `netguard` client. It checks the IP being dialed (after DNS
  resolution, on every connection and redirect) and refuses loopback, private,
  link-local (cloud metadata), CGNAT, multicast, unspecified, documentation
  and other special-purpose ranges, including IPv4-mapped and NAT64 forms.
- Installations can allow specific ranges (`COCON_HTTP_ALLOWED_CIDRS`).
- Environment proxies are ignored (they would hide the destination).
- Redirects: at most 10, http(s) only, each hop checked again.

## Consequences

- A database dump alone reveals no secrets; the master key must be protected
  and backed up (losing it loses all credentials).
- Self-hosters calling internal APIs must allow those ranges explicitly.
- The HTTP node is not idempotent: after a worker crash its run is marked
  interrupted instead of sending a POST twice.
- Redaction covers exact secret values; derived values (e.g. a signature
  computed from a secret) are not caught.

## Alternatives considered

- **pgcrypto in the database** — keys would travel to the database server and
  appear in query logs.
- **One master key for all data, no tenant keys** — simpler, but per-tenant
  crypto-shredding and later per-tenant KMS keys would need a re-encryption.
- **Hostname deny-lists / resolving before the request** — vulnerable to DNS
  rebinding; checking the dialed IP is the reliable point.
