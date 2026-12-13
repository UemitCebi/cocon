package runner_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/blob"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
)

// TestOutputOffload: outputs above the threshold are stored as blobs and
// read back transparently by downstream nodes, sub-workflow parents and the
// API; small outputs stay inline; pruning drops offloaded outputs too.
func TestOutputOffload(t *testing.T) {
	st, url := storetest.SetupURL(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	super, err := pgx.Connect(ctx, storetest.WithUser(t, url, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(context.Background()) }()
	fs, err := blob.NewFS(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	st.SetBlobs(fs)
	st.SetOffloadThreshold(1024)
	e := newEnv(t, st, 2, runner.WorkerConfig{Lease: 2 * time.Second, PollInterval: 20 * time.Millisecond})
	go func() { _ = runner.NewScheduler(e.engine, 50*time.Millisecond, e.log).Run(ctx) }()

	called := `{"id":"in","name":"in","type":"core.workflowTrigger@1","settings":{}}`
	child, _ := e.publish(func(uuid.UUID) string {
		return wf(called+","+node("tag", "core.set@1", `{"fields":{"child":true}}`, ""), conn("in", "main", "tag", "main"))
	})
	w, v := e.publish(func(uuid.UUID) string {
		return wf(trigger+","+node("big", "core.set@1", `{"fields":{"pad":"`+strings.Repeat("x", 200)+`"}}`, "")+","+
			node("sub", "core.executeWorkflow@1", `{"workflowId":"`+child.String()+`"}`, "")+","+
			node("count", "core.aggregate@1", `{"field":"all"}`, ""),
			conn("t", "main", "big", "main")+","+conn("big", "main", "sub", "main")+","+conn("sub", "main", "count", "main"))
	})
	var in []map[string]any
	for i := range 20 {
		in = append(in, map[string]any{"i": i})
	}
	input, _ := json.Marshal(in)
	id := e.start(w, v, string(input))
	waitStatus(t, st, e.tenant, id, "succeeded")

	offloaded := func(id uuid.UUID, node string) bool {
		t.Helper()
		var blobID *string
		var inline bool
		err := super.QueryRow(ctx, `SELECT o.items_blob, o.items IS NOT NULL FROM node_run_outputs o JOIN node_runs nr ON nr.id = o.node_run_id
			WHERE nr.execution_id = $1 AND nr.node_id = $2 AND o.port = 'main'`, id, node).Scan(&blobID, &inline)
		if err != nil {
			t.Fatalf("%s: %v", node, err)
		}
		return blobID != nil && !inline
	}
	if !offloaded(id, "big") || !offloaded(id, "sub") || offloaded(id, "t") {
		t.Errorf("offloaded: big %v sub %v, small trigger output %v", offloaded(id, "big"), offloaded(id, "sub"), offloaded(id, "t"))
	}
	if out := e.output(id, "sub", "main"); len(out) != 20 || out[19]["child"] != true || out[19]["i"] != json.Number("19") {
		t.Errorf("read back through the parent: %d items", len(out))
	}
	if out := e.output(id, "count", "main"); len(out) != 1 {
		t.Errorf("aggregate: %v", out)
	} else if all, _ := out[0]["all"].([]any); len(all) != 20 {
		t.Errorf("aggregate saw %d items", len(all))
	}
	kids, err := childrenOf(ctx, super, id)
	if err != nil || len(kids) != 1 || !offloaded(kids[0], "in") {
		t.Errorf("child trigger output offloaded: %v %v", kids, err)
	}

	// Pruning removes offloaded outputs and their refs; the blobs become collectable.
	if _, err := super.Exec(ctx, "UPDATE executions SET finished_at = now() - interval '400 days'"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneData(ctx, time.Hour, 100); err != nil {
		t.Fatal(err)
	}
	if raw, err := st.LoadOutputItems(ctx, e.tenant, id, store.InputRef{FromNode: "big", FromPort: "main"}); err != nil || raw != nil {
		t.Errorf("after pruning: %d bytes %v", len(raw), err)
	}
	if _, err := super.Exec(ctx, "UPDATE blobs SET created_at = now() - interval '3 days'"); err != nil {
		t.Fatal(err)
	}
	if n, err := st.CollectBlobs(ctx, store.BlobGrace, 100); err != nil || n < 3 {
		t.Errorf("collected %d %v", n, err)
	}
}
