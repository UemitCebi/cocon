---
title: nodes/pgnode module
status: current
summary: Postgres node (postgres.query@1) — parameterized queries, insert/update/upsert, exact value conversion — and the postgres credential type.
related_code:
  - internal/nodes/pgnode
---

# nodes/pgnode

## Responsibility

The `postgres.query@1` node ([engine design §8](../../ENGINE.md)) and the
`postgres` credential type. Connections use the [netguard](netguard.md)
dialer, so internal databases need `COCON_HTTP_ALLOWED_CIDRS` like HTTP.

## Key files

Package `cocon.xebi.io/internal/nodes/pgnode`.

- `pgnode.go` — `Node` (`New(policy)`), `ValidateParams`, statement building, value conversion, `CredentialType`.
- `pgnode_test.go` — against a Postgres container: insert/update/upsert, injection attempt, error classes, blocked destination, save-time validation through `graph.Compile`.

## Interfaces / contracts

- `operation`:
  - `executeQuery` (default): `query` is fixed SQL with `$1…` placeholders; `parameters` (array, expressions allowed) are bound per item.
  - `insert`, `update`, `upsert`: `table` (`t` or `schema.t`), `columns` (column → value), `where` (update, required; equality AND), `conflictColumns` (upsert). All use `RETURNING *`.
- **Saved definitions are checked** (`sdk.ParamValidator`): no `{{ }}` in `query`, identifiers must match `[A-Za-z_][A-Za-z0-9_]{0,62}`, update needs `where`, upsert needs `conflictColumns`. Expressions can only ever bind values; identifiers are quoted with `pgx.Identifier`.
- Output: one item per returned row (lineage to the input item); statements without result columns emit `{rowsAffected}`. At most 50,000 rows per run.
- Values: `bigint` stays exact; `numeric` → exact JSON number; `json`/`jsonb` decoded with exact numbers; timestamps → RFC 3339 in UTC; `uuid` → text; `bytea` → base64; intervals → ISO 8601 duration.
- Parameters: integer JSON numbers are sent as `int64`, other numbers as text (Postgres parses them for `numeric`), objects/arrays as JSON text, so an array computed by an expression lands in a `json`/`jsonb` column as JSON (the `columns` description says so for agents, who otherwise build JSON strings by hand). Params arrive in the SDK value domain (`json.Number`), whether literal or computed. Description mode `perItem`.
- Errors: SQL errors (syntax, constraints, permissions, authentication) are permanent with SQLSTATE; serialization failures, deadlocks and connection failures retryable.
- Credential `postgres`: `host`, `port` (5432), `database`, `user`, `password` (secret), `sslmode` (`prefer`). In a workflow the slot is `db`: `"credentials": {"db": {"id": "<credential id>"}}` (ADR 0022).
- One connection per node run, no transaction across items (each statement commits on its own). Not idempotent.

## Gotchas

- pgx returns `timestamptz` in the process's local zone; the node converts to UTC so results do not depend on the worker host.
