---
title: nodes/sftpnode module
status: current
summary: The SFTP node sftp.file@1 (upload, download, list, delete, rename) with the sftp credential type (pinned host key, password or private key), the netguard dialer, atomic uploads, and the sftptest in-process SSH/SFTP server (ADR 0039).
related_code:
  - internal/nodes/sftpnode
---

# nodes/sftpnode

## Responsibility

`internal/nodes/sftpnode` holds the `sftp.file@1` node and the `sftp`
credential type ([ADR 0039](../../decisions/0039-sftp.md)). It uses
`github.com/pkg/sftp` over `golang.org/x/crypto/ssh`; the TCP connection
comes from the [netguard](netguard.md) dialer.

## Key files

- `sftpnode.go` — `New(policy)`, `Describe`, `ValidateParams`, `Execute` (connects once per node run when there are items, then per-item `upload`/`download`/`list`/`remove`/`rename`), `connect` (dial, handshake with a deadline, close on context end), `authMethods`, `parseHostKeys` and the host key callback (`hostKeyError` names the offered fingerprint), `replace` (posix-rename or remove + rename), `classify`, `CredentialType`.
- `sftptest/sftptest.go` — `Start(t)`: an in-process SSH server on 127.0.0.1 with pkg/sftp's in-memory file system shared by all connections; password and ed25519 key auth; returns host key (authorized_keys form and fingerprint) and a client key; `Client(t)` for setup and assertions.
- `sftpnode_test.go` — every operation, key and password auth, replacing files, repeated rename and delete, host key formats, error codes, the network guard.

## Interfaces / contracts

- Params: `operation` (`upload`|`download`|`list`|`delete`|`rename`), `path`, `newPath`, `pattern`, `maxEntries` (default 1000, at most 50,000), `createDirs`, `binaryField` (default `data`). Mode `perItem`, category `action` (fixtures pin it), idempotent.
- Outputs: upload `{path, size}`; download `{path, name, size, modTime}` plus the binary data; list one item per entry `{path, name, size, modTime, isDir}` sorted by name; delete `{path, deleted}`; rename `{path, newPath}`.
- Credential `sftp`: `host`, `port` (default 22), `username`, `password` (secret), `privateKey` (secret), `passphrase` (secret), `hostKey` (required).
- Error codes: `sftp_no_such_file`, `sftp_permission_denied`, `sftp_status_<n>`, `sftp_auth`, `sftp_host_key` (permanent); connection errors retryable.

## Gotchas

- Upload with a `path` ending in `/` (or empty) appends the binary data's file name; without one the node fails.
- Temporary upload files are named `.{name}.{hex}.part`; a crash mid-upload can leave one behind.
- With only fingerprints pinned, any host key type is offered; with keys pinned, only their types (RSA also as `rsa-sha2-*`).
- `TestSFTPNode` (`internal/api`) is the end-to-end reference: a partner's CSV files are listed by pattern, downloaded, parsed and moved to `/done`.
