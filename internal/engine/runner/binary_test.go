package runner_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/blob"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/s3"
	"cocon.xebi.io/internal/s3/s3test"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/pkg/sdk"
)

// TestBinaryData: nodes store and read binary data through the engine;
// items carry references only; executions record the blobs they use; a
// reference to another tenant's blob is refused; sub-workflows receive
// binary data; unreferenced blobs are collected (ADR 0024). It runs on
// the filesystem and the S3 backend (ADR 0038).
func TestBinaryData(t *testing.T) {
	fs, err := blob.NewFS(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	testBinaryData(t, fs)
}

func TestBinaryDataS3(t *testing.T) {
	c, err := s3.New(s3test.Start(t, "blobs"), http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	b, err := blob.NewS3(c, "blobs", "cocon", t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	testBinaryData(t, b)
}

func testBinaryData(t *testing.T, be blob.Backend) {
	st, url := storetest.SetupURL(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	super, err := pgx.Connect(ctx, storetest.WithUser(t, url, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(context.Background()) }()
	st.SetBlobs(be)
	e := newEnv(t, st, 2, runner.WorkerConfig{Lease: 2 * time.Second, PollInterval: 20 * time.Millisecond})
	go func() { _ = runner.NewScheduler(e.engine, 50*time.Millisecond, e.log).Run(ctx) }()

	pdf := "%PDF-1.7\x00\xff binary"
	var uploaded string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = w.Write([]byte(pdf))
			return
		}
		b, _ := io.ReadAll(r.Body)
		uploaded = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	// Download a PDF, pass it through a sub-workflow, upload it again.
	called := `{"id":"in","name":"in","type":"core.workflowTrigger@1","settings":{}}`
	child, _ := e.publish(func(uuid.UUID) string {
		return wf(called+","+node("keep", "core.noop@1", "", ""), conn("in", "main", "keep", "main"))
	})
	w, v := e.publish(func(uuid.UUID) string {
		return wf(trigger+","+node("get", "http.request@1", `{"url":"`+srv.URL+`/report.pdf"}`, "")+","+
			node("sub", "core.executeWorkflow@1", `{"workflowId":"`+child.String()+`"}`, "")+","+
			node("put", "http.request@1", `{"method":"POST","url":"`+srv.URL+`/upload","bodyType":"binary"}`, ""),
			conn("t", "main", "get", "main")+","+conn("get", "main", "sub", "main")+","+conn("sub", "main", "put", "main"))
	})
	id := e.start(w, v, `{}`)
	waitStatus(t, st, e.tenant, id, "succeeded")
	if uploaded != pdf {
		t.Errorf("uploaded %q", uploaded)
	}
	raw, err := st.LoadOutputItems(ctx, e.tenant, id, store.InputRef{FromNode: "get", FromPort: "main"})
	if err != nil || strings.Contains(string(raw), "%PDF") || !strings.Contains(string(raw), `"mimeType": "application/pdf"`) {
		t.Fatalf("items must carry references only: %s %v", raw, err)
	}
	var items []sdk.Item
	err = sdk.DecodeJSON(raw, &items)
	if err != nil {
		t.Fatal(err)
	}
	ref := items[0].Binary["data"]
	r, _, err := st.ExecutionBlob(ctx, e.tenant, id, ref.ID)
	if err != nil {
		t.Fatalf("parent ref: %v", err)
	}
	_ = r.Close()
	kids, err := childrenOf(ctx, super, id)
	if err != nil || len(kids) != 1 {
		t.Fatalf("children %v %v", kids, err)
	}
	if r, _, err := st.ExecutionBlob(ctx, e.tenant, kids[0], ref.ID); err != nil {
		t.Errorf("child ref: %v", err)
	} else {
		_ = r.Close()
	}

	// Another tenant cannot open it, nor reference it from its items.
	other := newEnv(t, st, 0, runner.WorkerConfig{})
	if _, _, err := st.OpenBlob(ctx, other.tenant, ref.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other tenant opened the blob: %v", err)
	}
	fw, fv := other.deploy(wf(trigger+","+node("f", "test.forge@1", `{"id":"`+ref.ID+`"}`, ""), conn("t", "main", "f", "main")))
	forged := other.start(fw, fv, `{}`)
	other.wait(forged)
	if nr := other.nodeRun(forged, "f"); nr.Status != "failed" || !strings.Contains(string(nr.Error), "unknown binary data") {
		t.Errorf("forged reference: %s %s", nr.Status, nr.Error)
	}

	// Garbage collection: referenced blobs stay; once the executions are
	// pruned their blobs go, file included.
	orphan, err := st.PutBlob(ctx, e.tenant, strings.NewReader("orphan"), sdk.BlobMeta{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, "UPDATE blobs SET created_at = now() - interval '3 days'"); err != nil {
		t.Fatal(err)
	}
	if n, err := st.CollectBlobs(ctx, store.BlobGrace, 100); err != nil || n != 1 {
		t.Fatalf("collect orphan: %d %v", n, err)
	}
	if _, _, err := st.OpenBlob(ctx, e.tenant, orphan.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("orphan still there: %v", err)
	}
	if _, err := be.Open(ctx, e.tenant, orphan.ID); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("orphan file still there: %v", err)
	}
	if _, err := super.Exec(ctx, "UPDATE executions SET finished_at = now() - interval '400 days' WHERE tenant_id = $1", e.tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PruneData(ctx, time.Hour, 100); err != nil {
		t.Fatal(err)
	}
	if n, err := st.CollectBlobs(ctx, store.BlobGrace, 100); err != nil || n != 1 {
		t.Fatalf("collect after pruning: %d %v", n, err)
	}
	if _, err := be.Open(ctx, e.tenant, ref.ID); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("file of the collected blob: %v", err)
	}
}

// childrenOf lists an execution's children (superuser connection).
func childrenOf(ctx context.Context, super *pgx.Conn, id uuid.UUID) ([]uuid.UUID, error) {
	rows, err := super.Query(ctx, "SELECT id FROM executions WHERE parent_execution_id = $1", id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}
