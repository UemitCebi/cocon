package store_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/audit"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
)

// TestAuditLog: events are written ahead and completed once, the app
// cannot change or delete them, other tenants cannot see them, and
// retention prunes old ones per tenant (ADR 0030).
func TestAuditLog(t *testing.T) {
	st, url := storetest.SetupURL(t)
	ctx := context.Background()
	super, err := pgx.Connect(ctx, storetest.WithUser(t, url, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	app, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close(ctx) }()

	tenant, other := createTenant(t, st, "audit-a"), createTenant(t, st, "audit-b")
	project := storetest.Project(t, st, tenant, "p")
	begin := func(tn uuid.UUID, parent *uuid.UUID) uuid.UUID {
		t.Helper()
		id := uuid.Must(uuid.NewV7())
		if err := st.BeginEvent(ctx, audit.Begin{ID: id, ParentID: parent, TenantID: tn, UserID: uuid.New(), TokenID: uuid.New(),
			TokenKind: "agent", Capabilities: []string{"invoke"}, Via: audit.ViaAPI, Action: "POST /v1/x/{id}",
			Targets: map[string]string{"id": "x"}}); err != nil {
			t.Fatal(err)
		}
		return id
	}

	// Write ahead, then complete with the authorized project.
	id := begin(tenant, nil)
	child := begin(tenant, &id)
	sum := make([]byte, 32)
	if err := st.EndEvent(ctx, audit.End{ID: id, TenantID: tenant, ProjectID: &project, Targets: map[string]string{"id": "x", "location": "/v1/y"},
		BodySHA256: sum, BodyBytes: 7, Status: 403, ErrorCode: "forbidden", Error: "no"}); err != nil {
		t.Fatal(err)
	}
	evs, err := st.AuditEvents(ctx, tenant, store.AuditFilter{Limit: 10})
	if err != nil || len(evs) != 2 {
		t.Fatalf("events %v %v", evs, err)
	}
	if evs[0].ID != child || evs[0].ParentID == nil || *evs[0].ParentID != id || evs[0].FinishedAt != nil {
		t.Errorf("child %+v", evs[0])
	}
	e := evs[1]
	if e.FinishedAt == nil || *e.Status != 403 || e.ErrorCode != "forbidden" || *e.ProjectID != project ||
		e.Targets["location"] != "/v1/y" || *e.RequestBytes != 7 || len(e.RequestSHA256) != 64 {
		t.Errorf("finished %+v", e)
	}
	if evs, _ := st.AuditEvents(ctx, tenant, store.AuditFilter{Limit: 10, ProjectID: &project}); len(evs) != 1 {
		t.Errorf("project filter: %d", len(evs))
	}
	if evs, _ := st.AuditEvents(ctx, tenant, store.AuditFilter{Limit: 10, Before: &child}); len(evs) != 1 || evs[0].ID != id {
		t.Errorf("cursor: %v", evs)
	}
	if evs, _ := st.AuditEvents(ctx, other, store.AuditFilter{Limit: 10}); len(evs) != 0 {
		t.Errorf("other tenant sees %d events", len(evs))
	}

	// Complete is once; history cannot change, even for the owner.
	if err := st.EndEvent(ctx, audit.End{ID: id, TenantID: tenant, Status: 200}); err == nil {
		t.Error("a complete event was completed again")
	}
	if _, err := super.Exec(ctx, "UPDATE audit_events SET status = 200 WHERE id = $1", id); err == nil {
		t.Error("a complete event changed")
	}
	if _, err := super.Exec(ctx, "UPDATE audit_events SET project_id = $2 WHERE id = $1", child, uuid.New()); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, "UPDATE audit_events SET project_id = $2 WHERE id = $1", child, project); err == nil {
		t.Error("a set project changed")
	}
	for _, q := range []string{"UPDATE audit_events SET action = 'x'", "DELETE FROM audit_events"} {
		if _, err := app.Exec(ctx, q); err == nil {
			t.Errorf("the app may run %q", q)
		}
	}
	if _, err := super.Exec(ctx, "DELETE FROM audit_events WHERE id = $1", id); err == nil {
		t.Error("an event was deleted outside retention")
	}

	// Retention: per tenant, null keeps forever, batches.
	old := begin(tenant, nil)
	theirs := begin(other, nil)
	if _, err := super.Exec(ctx, "UPDATE audit_events SET created_at = now() - interval '400 days' WHERE id = ANY($1)", []uuid.UUID{old, theirs, child}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetRetention(ctx, other, store.Retention{}); err != nil {
		t.Fatal(err)
	}
	if n, err := st.PruneAudit(ctx, 1); err != nil || n != 1 {
		t.Fatalf("prune batch: %d %v", n, err)
	}
	if n, err := st.PruneAudit(ctx, 100); err != nil || n != 1 {
		t.Fatalf("prune rest: %d %v", n, err)
	}
	evs, _ = st.AuditEvents(ctx, tenant, store.AuditFilter{Limit: 10})
	if len(evs) != 1 || evs[0].ID != id {
		t.Errorf("after prune: %v", evs)
	}
	if evs, _ := st.AuditEvents(ctx, other, store.AuditFilter{Limit: 10}); len(evs) != 1 || evs[0].ID != theirs {
		t.Errorf("kept forever: %v", evs)
	}
}
