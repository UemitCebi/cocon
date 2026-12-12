package store_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/workflow"
)

// TestVersionContent covers ADR 0022: a version stores the exact bytes its id
// hashes, loading never recomputes the id, and versions written before the
// content column load from their definition, upgraded in memory.
func TestVersionContent(t *testing.T) {
	st := storetest.Setup(t)
	ctx := context.Background()
	tenant := createTenant(t, st, "versions")
	project := storetest.Project(t, st, tenant, "p")
	wf := uuid.Must(uuid.NewV7())
	if err := st.CreateWorkflow(ctx, tenant, project, wf, "wf"); err != nil {
		t.Fatal(err)
	}
	const src = `{"schemaVersion":2,"name":"Orders","ui":{"positions":{"t":[0,0]}},"settings":{},
	 "nodes":[{"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
	          {"id":"h","name":"Fetch","type":"http.request@1","params":{"n":1e2,"big":12345678901234567890},"credentials":{"auth":{"id":"c-1"}},"settings":{}}],
	 "connections":[{"from":"t","fromPort":"main","to":"h","toPort":"main"}]}`
	def, err := workflow.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.SaveVersion(ctx, tenant, wf, def, store.VersionPublished, "", "v1")
	if err != nil {
		t.Fatal(err)
	}
	var row sqlcgen.WorkflowVersion
	if err := st.InTenant(ctx, tenant, func(q *sqlcgen.Queries) error {
		row, err = q.GetWorkflowVersion(ctx, sqlcgen.GetWorkflowVersionParams{WorkflowID: wf, ID: id})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !row.Content.Valid || workflow.ContentID([]byte(row.Content.String)) != id {
		t.Fatalf("content %q does not hash to %s", row.Content.String, id)
	}

	loaded, err := st.LoadDefinition(ctx, tenant, wf, id)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Name != "Orders" || loaded.UI["positions"] == nil || loaded.Nodes[0].Credentials["auth"].ID != "c-1" {
		t.Errorf("loaded %+v", loaded)
	}
	if again, _ := loaded.VersionID(); again != id {
		t.Errorf("reloaded definition hashes to %s, want %s", again, id)
	}
	if p := loaded.Nodes[0].Params; p["n"].(interface{ String() string }).String() != "100" || p["big"].(interface{ String() string }).String() != "12345678901234567890" {
		t.Errorf("params %v", p)
	}

	// Moving a node or renaming the workflow keeps the version.
	def.Name, def.UI = "Renamed", map[string]any{"positions": map[string]any{"t": []any{1, 1}}}
	if same, _ := st.SaveVersion(ctx, tenant, wf, def, store.VersionPublished, "", "layout"); same != id {
		t.Errorf("layout change made a new version %s", same)
	}

	// A version from before ADR 0022: a v1 definition, no content, an id
	// that is not its current hash. It loads, upgraded, under its own id.
	const legacyID = "sha256:0000000000000000000000000000000000000000000000000000000000000001"
	legacy := `{"schemaVersion":1,"name":"old","settings":{},"nodes":[{"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},{"id":"h","name":"h","type":"http.request@1","credentials":{"auth":"c-9"},"settings":{}}],"connections":[{"from":"t","fromPort":"main","to":"h","toPort":"main"}]}`
	if err := st.InTenant(ctx, tenant, func(q *sqlcgen.Queries) error {
		return q.InsertWorkflowVersion(ctx, sqlcgen.InsertWorkflowVersionParams{WorkflowID: wf, ID: legacyID, TenantID: tenant,
			Kind: string(store.VersionPublished), Definition: []byte(legacy)})
	}); err != nil {
		t.Fatal(err)
	}
	old, err := st.LoadDefinition(ctx, tenant, wf, legacyID)
	if err != nil {
		t.Fatal(err)
	}
	if old.SchemaVersion != workflow.SchemaVersion || old.Nodes[1].Credentials["auth"].ID != "c-9" || old.Name != "old" {
		t.Errorf("legacy %+v", old)
	}
}
