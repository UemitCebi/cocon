---
title: crypto module
status: current
summary: Envelope encryption primitives — master key parsing, tenant key wrapping, AES-256-GCM sealing of credential data with associated data.
related_code:
  - internal/crypto
---

# crypto

## Responsibility

Pure encryption helpers for credentials ([ADR 0018](../../decisions/0018-credentials-and-outbound-http.md)).
No storage, no configuration loading.

## Key files

Package `cocon.xebi.io/internal/crypto`.

- `crypto.go` — `ParseMasterKey`, `MasterKey.WrapTenantKey`/`UnwrapTenantKey`, `SealData`/`OpenData`, `Seal`/`Open`, `NewKey`.

## Interfaces / contracts

- All keys are 32 bytes (AES-256-GCM); nonces are random and prepended.
- Associated data: `tenant-key:<tenant>` for tenant keys; the caller's AAD for data, plus `data-key:<aad>` for the wrapped data key.
- Every authentication failure is `ErrDecrypt` (no detail about which layer).
- `MasterKey.ID()` (`mk_` + 12 hex chars of a SHA-256) identifies a key without revealing it.

## Gotchas

- The master key accepts std or URL base64, padded or not.
