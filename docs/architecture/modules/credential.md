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

- `vault.go` — `Vault` (`Create`, `Update`, `Rename`, `Delete`, `List`, `ForWorkflow`, `WithPreviousMasterKey`, `RotateMasterKey`), errors.
- `vault_test.go` — integration tests: project boundary, tenant isolation, wrong master key, no plaintext, concurrent first use; `TestRotateMasterKey`: reading during the switch, re-wrap counts, idempotence, an unknown master key reported.

## Interfaces / contracts

- Data is validated against the `sdk.CredentialType` (required fields, no unknown fields, scalars only).
- The tenant key is created on first use; concurrent first uses converge on one key (`ON CONFLICT DO NOTHING` + re-read).
- `ForWorkflow` only returns credentials of the workflow's project; anything else is `ErrNotFound`. It returns `Resolved{Credential, Secrets}`; `Secrets` are the secret field values for redaction.
- `List` and `Get` return metadata only.
- Master key rotation ([ADR 0048](../../decisions/0048-master-key-rotation.md)): a tenant key opens with the current master key or, if set with `WithPreviousMasterKey`, the previous one, chosen by its `master_key_id`; new tenant keys always use the current key. `RotateMasterKey` re-wraps (never re-encrypts) every tenant key on the previous key, one transaction per tenant with `FOR UPDATE`, skips keys already on the current key, and returns `RotationResult{Rewrapped, Current, Tenants}`; keys on neither key are joined into the error after all other tenants.
- Errors: `ErrNotFound`, `ErrNameTaken`, `ErrUnknownType`, `ErrInvalidData` (fields do not match the type), `ErrNoMasterKey`, `ErrWrongMasterKey` (tenant key wrapped by a key that is not configured).
- Without a master key every operation returns `ErrNoMasterKey`.

## Gotchas

- Deleting a credential does not check workflow references; runs fail with "not found".
- `Update` replaces all fields; merging unchanged secret fields is the API's job.

## Delegated grants

[ADR 0053](../../decisions/0053-oauth2-authorization-code.md) keeps the
configuration, transaction and tokens in the same encrypted credential.
`oauth.go` permits only catalog fields on create and replacement. It reads
and updates private grant fields with `LockOAuthCredential` inside the
tenant transaction. Workflow resolution checks the project before taking
the lock, then checks expiry after locking. Refresh starts 30 seconds before
expiry or halfway through short lifetimes. Only the access token and
resource origin reach the HTTP node. The worker receives secret strings
separately for redaction.

## Shared delegated requests

The HTTP and declarative nodes share `internal/credential/resource.go`
for resource origin checks, redirect prevention and detection of reflected
access tokens before response mapping ([ADR 0054](../../decisions/0054-declarative-oauth-pagination.md)).

## Google Workspace

`grant.googleWorkspace` checks the exact endpoint pair and one allowed
resource origin for [ADR 0056](../../decisions/0056-google-oauth.md).
Validation and authorization use the same predicate. Only matching
configurations request offline consent. Grant exchange and refresh use
the standard vault path.
