// Package storetest starts a real Postgres for integration tests, prepared
// like a managed Postgres service in production (ADR 0047): an admin role
// with CREATEROLE but no superuser or BYPASSRLS owns the database and creates
// the roles with deploy/postgres/roles.psql, migrations are applied as the
// non-superuser cocon_owner, and the application connects as cocon_app.
package storetest

import (
	"context"
	"net/url"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/google/uuid"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
)

// Setup starts Postgres 18 and returns a migrated Store. It skips the test
// under -short or when Docker is unavailable.
func Setup(t testing.TB, opts ...store.Option) *store.Store {
	t.Helper()
	st, _ := SetupURL(t, opts...)
	return st
}

// SetupURL is Setup that also returns the cocon_app connection URL, for
// tests that start cocon processes against the database.
func SetupURL(t testing.TB, opts ...store.Option) (*store.Store, string) {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test (needs Docker)")
	}
	if tt, ok := t.(*testing.T); ok {
		testcontainers.SkipIfProviderIsNotHealthy(tt)
	}
	ctx := context.Background()

	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Dir(file)
	ctr, err := postgres.Run(ctx, "postgres:18-alpine",
		postgres.WithDatabase("cocon"),
		postgres.WithUsername("cocon"),
		postgres.WithPassword("cocon"),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			HostFilePath:      filepath.Join(dir, "..", "..", "..", "deploy", "postgres", "roles.psql"),
			ContainerFilePath: "/cocon/roles.psql",
			FileMode:          0o644,
		}),
		postgres.WithInitScripts(filepath.Join(dir, "testdata", "managed-admin.sh")),
		postgres.BasicWaitStrategies(),
	)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	superURL, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}

	m, err := store.NewMigrator(WithUser(t, superURL, "cocon_owner"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("migrate up: %v", err)
	}

	appURL := WithUser(t, superURL, "cocon_app")
	st, err := store.Open(ctx, appURL, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st, appURL
}

// WithUser swaps the credentials in a connection URL (password = role name in tests).
func WithUser(t testing.TB, raw, role string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, role)
	return u.String()
}

// Tenant creates a tenant and returns its ID.
func Tenant(t testing.TB, st *store.Store, slug string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	ctx := context.Background()
	err := st.Admin(ctx, func(q *sqlcgen.Queries) error {
		tn, err := q.CreateTenant(ctx, sqlcgen.CreateTenantParams{ID: uuid.Must(uuid.NewV7()), Slug: slug, Name: slug})
		id = tn.ID
		return err
	})
	if err != nil {
		t.Fatalf("create tenant %s: %v", slug, err)
	}
	return id
}

// Project creates a project in a tenant and returns its ID.
func Project(t testing.TB, st *store.Store, tenant uuid.UUID, name string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	id := uuid.Must(uuid.NewV7())
	if err := st.InTenant(ctx, tenant, func(q *sqlcgen.Queries) error {
		_, err := q.CreateProject(ctx, sqlcgen.CreateProjectParams{ID: id, TenantID: tenant, Name: name})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}
