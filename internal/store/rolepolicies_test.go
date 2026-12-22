package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
)

// definerAccess is every (table, command) the cross-tenant function owners may
// touch (ADR 0047). Adding an entry is a security review: the role then reads
// or changes that table across tenants inside its SECURITY DEFINER functions.
var definerAccess = map[string][]string{
	"cocon_auth": {
		"api_tokens SELECT", "users SELECT",
	},
	"cocon_queue": {
		"agent_traces SELECT", "agent_traces UPDATE",
		"approvals DELETE", "approvals SELECT", "approvals UPDATE",
		"audit_events DELETE", "audit_events SELECT",
		"blob_refs SELECT", "blobs SELECT", "error_triggers SELECT", "executions SELECT",
		"node_runs SELECT", "node_runs UPDATE",
		"regression_notices SELECT", "schedules SELECT",
		"webhook_deliveries DELETE", "webhook_deliveries SELECT", "webhooks SELECT",
		"workflow_seen_keys DELETE", "workflow_seen_keys SELECT",
		"workflow_versions SELECT", "workflows SELECT",
	},
}

// TestRolePolicies checks the role model of ADR 0047 in the catalog: no cocon
// role bypasses RLS, the application is not a member of the definer roles, and
// each definer role has exactly one policy per granted command on RLS tables,
// bound to current_user, matching the reviewed list above.
func TestRolePolicies(t *testing.T) {
	_, appURL := storetest.SetupURL(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, storetest.WithUser(t, appURL, "cocon_owner"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })

	list := func(sql string, args ...any) []string {
		t.Helper()
		rows, err := conn.Query(ctx, sql, args...)
		if err != nil {
			t.Fatal(err)
		}
		out, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(out)
		return out
	}

	if got := list(`SELECT rolname FROM pg_roles WHERE rolname IN ('cocon_owner', 'cocon_app', 'cocon_queue', 'cocon_auth') AND (rolbypassrls OR rolsuper)`); len(got) > 0 {
		t.Errorf("roles with BYPASSRLS or SUPERUSER: %v", got)
	}
	for role := range definerAccess {
		if got := list(`SELECT 'member' WHERE pg_has_role('cocon_app', $1::name, 'MEMBER')`, role); len(got) > 0 {
			t.Errorf("cocon_app is a member of %s: it would share its cross-tenant access", role)
		}

		grants := list(`
			SELECT g.table_name || ' ' || g.privilege_type
			FROM information_schema.role_table_grants g
			JOIN pg_class c ON c.relname = g.table_name AND c.relnamespace = 'public'::regnamespace
			WHERE g.grantee = $1 AND c.relrowsecurity`, role)
		policies := list(`
			SELECT tablename || ' ' || cmd FROM pg_policies
			WHERE schemaname = 'public' AND roles = ARRAY[$1::name]`, role)
		want := slices.Sorted(slices.Values(definerAccess[role]))
		if !slices.Equal(grants, want) {
			t.Errorf("%s grants on RLS tables = %v, reviewed list = %v", role, grants, want)
		}
		if !slices.Equal(policies, want) {
			t.Errorf("%s policies = %v, reviewed list = %v", role, policies, want)
		}

		bound := fmt.Sprintf("(CURRENT_USER = '%s'::name)", role)
		if loose := list(`
			SELECT tablename || ' ' || cmd FROM pg_policies
			WHERE roles = ARRAY[$1::name] AND permissive = 'PERMISSIVE'
			  AND (qual IS DISTINCT FROM $2 OR (cmd = 'UPDATE' AND with_check IS DISTINCT FROM $2))`, role, bound); len(loose) > 0 {
			t.Errorf("%s policies not bound to current_user: %v", role, loose)
		}
	}
	if got := list(`SELECT tablename || ' ' || policyname FROM pg_policies WHERE permissive <> 'PERMISSIVE'`); len(got) > 0 {
		t.Errorf("restrictive policies must be reviewed against ADR 0047 (scope them TO cocon_app): %v", got)
	}

	t.Run("membership alone gives no cross-tenant access", func(t *testing.T) {
		st, url := storetest.SetupURL(t)
		if _, _, _, err := auth.NewService(st).Bootstrap(ctx, "acme", "Acme", "owner@acme.example", time.Hour); err != nil {
			t.Fatal(err)
		}
		owner, err := pgx.Connect(ctx, storetest.WithUser(t, url, "cocon_owner"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = owner.Close(ctx) }()
		count := func() (n int) {
			if err := owner.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		if n := count(); n != 0 {
			t.Fatalf("cocon_owner (a member of cocon_auth) sees %d users without a tenant", n)
		}
		// As the role itself, as inside authenticate_token, the policy applies.
		if _, err := owner.Exec(ctx, `SET ROLE cocon_auth`); err != nil {
			t.Fatal(err)
		}
		if n := count(); n != 1 {
			t.Fatalf("cocon_auth sees %d users, want 1", n)
		}
	})
}

func TestCheckRoles(t *testing.T) {
	st, appURL := storetest.SetupURL(t)
	ctx := context.Background()
	if w, err := st.CheckRoles(ctx); err != nil || len(w) > 0 {
		t.Fatalf("CheckRoles on a fresh installation = %v, %v; want no warnings", w, err)
	}

	// Installations from before ADR 0047 still have BYPASSRLS on the
	// function owners: that works, with a warning.
	superURL := storetest.WithUser(t, appURL, "cocon") // the container's superuser
	conn, err := pgx.Connect(ctx, superURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	if _, err := conn.Exec(ctx, `ALTER ROLE cocon_queue BYPASSRLS`); err != nil {
		t.Fatal(err)
	}
	if w, err := st.CheckRoles(ctx); err != nil || len(w) != 1 || !strings.Contains(w[0], "cocon_queue") {
		t.Fatalf("CheckRoles with a legacy cocon_queue = %v, %v; want one warning", w, err)
	}

	// The application must never connect as a role that bypasses RLS.
	super, err := store.Open(ctx, superURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(super.Close)
	if _, err := super.CheckRoles(ctx); !errors.Is(err, store.ErrRoleBypassesRLS) {
		t.Fatalf("CheckRoles as a superuser = %v, want ErrRoleBypassesRLS", err)
	}
}
