# Golden workflow tests

Each `<name>.workflow.json` runs with `<name>.input.json` through real workers
and Postgres (`TestGolden` in `golden_test.go`); the execution status and every
node run's status, error message and output items must equal
`<name>.golden.json`.

After an intended behaviour change, regenerate and review the diff:

    go test ./internal/engine/runner -run TestGolden -update

Notes on recorded behaviour:
- `vat`: the ID 9007199254740993 passes the Code node as 9007199254740992 —
  JavaScript numbers are doubles (documented in the Code node module).
- Loop runs are keyed `<node>@<scope>`, e.g. `price@loop#1`.
