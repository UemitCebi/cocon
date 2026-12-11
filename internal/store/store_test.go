package store_test

import (
	"context"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/UemitCebi/cocon/internal/store"
	"github.com/UemitCebi/cocon/internal/store/sqlcgen"
)

// setup starts Postgres, applies migrations as cocon_owner (not a superuser)
// and returns a Store connected as cocon_app (subject to RLS), exactly like
// production. The superuser is only used by the init script.
func setup(t *testing.T) *store.Store {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test (needs Docker)")
	}
	testcontainers.SkipIfProviderIsNotHealthy(t)
	ctx := context.Background()

	ctr, err := postgres.Run(ctx, "postgres:18-alpine",
		postgres.WithDatabase("cocon"),
		postgres.WithUsername("cocon"),
		postgres.WithPassword("cocon"),
		postgres.WithInitScripts(filepath.Join("..", "..", "deploy", "postgres", "init", "01-roles.sql")),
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
	ownerURL := withUser(t, superURL, "cocon_owner")

	m, err := store.NewMigrator(ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Close() }()
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("migrate up: %v", err)
	}

	st, err := store.Open(ctx, withUser(t, superURL, "cocon_app"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

// withUser swaps the credentials in a connection URL (password = role name in tests).
func withUser(t *testing.T, raw, role string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, role)
	return u.String()
}

func createTenant(t *testing.T, st *store.Store, slug string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := st.Admin(context.Background(), func(q *sqlcgen.Queries) error {
		tn, err := q.CreateTenant(context.Background(), sqlcgen.CreateTenantParams{ID: uuid.Must(uuid.NewV7()), Slug: slug, Name: slug})
		id = tn.ID
		return err
	})
	if err != nil {
		t.Fatalf("create tenant %s: %v", slug, err)
	}
	return id
}

func TestTenantIsolation(t *testing.T) {
	st := setup(t)
	ctx := context.Background()
	tenantA := createTenant(t, st, "tenant-a")
	tenantB := createTenant(t, st, "tenant-b")

	err := st.InTenant(ctx, tenantA, func(q *sqlcgen.Queries) error {
		_, err := q.CreateProject(ctx, sqlcgen.CreateProjectParams{ID: uuid.Must(uuid.NewV7()), TenantID: tenantA, Name: "a-project"})
		return err
	})
	if err != nil {
		t.Fatalf("tenant A creates own project: %v", err)
	}

	listAs := func(tenant uuid.UUID) []sqlcgen.Project {
		var ps []sqlcgen.Project
		if err := st.InTenant(ctx, tenant, func(q *sqlcgen.Queries) (err error) {
			ps, err = q.ListProjects(ctx)
			return err
		}); err != nil {
			t.Fatalf("list projects: %v", err)
		}
		return ps
	}

	t.Run("owner tenant sees its project", func(t *testing.T) {
		if got := listAs(tenantA); len(got) != 1 || got[0].Name != "a-project" {
			t.Fatalf("tenant A projects = %+v", got)
		}
	})

	t.Run("other tenant sees nothing", func(t *testing.T) {
		if got := listAs(tenantB); len(got) != 0 {
			t.Fatalf("tenant B must not see tenant A data, got %+v", got)
		}
	})

	t.Run("no tenant context sees nothing", func(t *testing.T) {
		var ps []sqlcgen.Project
		_ = st.Admin(ctx, func(q *sqlcgen.Queries) (err error) { ps, err = q.ListProjects(ctx); return err })
		if len(ps) != 0 {
			t.Fatalf("query without tenant must return no rows, got %+v", ps)
		}
	})

	t.Run("cannot write into another tenant", func(t *testing.T) {
		err := st.InTenant(ctx, tenantB, func(q *sqlcgen.Queries) error {
			_, err := q.CreateProject(ctx, sqlcgen.CreateProjectParams{ID: uuid.Must(uuid.NewV7()), TenantID: tenantA, Name: "smuggled"})
			return err
		})
		if err == nil {
			t.Fatal("tenant B inserted a row for tenant A; RLS WITH CHECK not enforced")
		}
		if got := listAs(tenantA); len(got) != 1 {
			t.Fatalf("tenant A should still have exactly 1 project, got %d", len(got))
		}
	})

	t.Run("InTenant rejects nil tenant", func(t *testing.T) {
		if err := st.InTenant(ctx, uuid.Nil, func(*sqlcgen.Queries) error { return nil }); err == nil {
			t.Fatal("expected error for nil tenant")
		}
	})
}
