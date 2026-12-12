package store_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/store/storetest"
)

func setup(t *testing.T) *store.Store { return storetest.Setup(t) }

func createTenant(t *testing.T, st *store.Store, slug string) uuid.UUID {
	return storetest.Tenant(t, st, slug)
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

// TestEveryTenantTableHasForcedRLS guards against a migration adding a
// tenant-scoped table without row-level security (ADR 0004).
func TestEveryTenantTableHasForcedRLS(t *testing.T) {
	st := setup(t)
	tables, err := st.UnprotectedTenantTables(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) > 0 {
		t.Fatalf("tables with tenant_id but without ENABLE + FORCE ROW LEVEL SECURITY: %v", tables)
	}
}
