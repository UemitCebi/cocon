---
title: Testing guide
status: current
summary: How to run and write tests, and what the CI expects to be green.
---

# Testing guide

## Running the tests

```bash
task test                 # all tests incl. integration (needs Docker), with -race
task test:unit            # unit tests only (-short)
go test ./internal/store -run TestTenantIsolation -v   # a single test
```

## What CI enforces

`.github/workflows/ci.yml` on every PR: `go vet`, `go test -race` (incl.
integration tests), `go build`, golangci-lint, `sqlc diff` (generated code is
current), Docker build. `.github/workflows/maat.yml` runs `maat check`.

## Writing tests

- Tests live next to the code (`*_test.go`); table-driven where it fits.
- **Integration tests** use [testcontainers-go](https://golang.testcontainers.org)
  with `postgres:18-alpine`, apply the real migrations and connect as
  `cocon_app`, exactly like production. They skip under `-short` or without Docker.
- **Tenant isolation is tested, not assumed:** every new tenant-scoped table
  gets a cross-tenant test like `internal/store/store_test.go`
  ([ADR 0004](../decisions/0004-multi-tenancy-rls.md)).
