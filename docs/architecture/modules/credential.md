---
title: credential module
status: current
summary: Credential vault — create/update/rename/delete/list encrypted credentials per project, lazy tenant keys, decryption for workflow runs with secrets for redaction.
related_code:
  - internal/credential
---

# credential

## Responsibility

Stores and resolves credentials ([ADR 0018](../../decisions/0018-credentials-and-outbound-http.md)).
Uses `store` for persistence (tables `tenant_keys`, `credentials`, RLS) and
`crypto` for sealing. The API (step 10) will call it; workers call
`ForWorkflow` through `runner.CredentialResolver`.

## Key files

Package `cocon.xebi.io/internal/credential`.

- `vault.go` — `Vault` (`Create`, `Update`, `Rename`, `Delete`, `List`, `ForWorkflow`), errors.
- `vault_test.go` — integration tests: project boundary, tenant isolation, wrong master key, no plaintext, concurrent first use.

## Interfaces / contracts

- Data is validated against the `sdk.CredentialType` (required fields, no unknown fields, scalars only).
- The tenant key is created on first use; concurrent first uses converge on one key (`ON CONFLICT DO NOTHING` + re-read).
- `ForWorkflow` only returns credentials of the workflow's project; anything else is `ErrNotFound`. It returns `Resolved{Credential, Secrets}`; `Secrets` are the secret field values for redaction.
- `List` and `Get` return metadata only.
- Errors: `ErrNotFound`, `ErrNameTaken`, `ErrUnknownType`, `ErrInvalidData` (fields do not match the type), `ErrNoMasterKey`.
- Without a master key every operation returns `ErrNoMasterKey`.

## Gotchas

- Deleting a credential does not check workflow references; runs fail with "not found".
- `Update` replaces all fields; merging unchanged secret fields is the API's job.
