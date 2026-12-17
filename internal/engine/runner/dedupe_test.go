package runner_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store/storetest"
)

// TestDedupe (ADR 0040): core.dedupe passes on only keys the workflow has
// not seen; keys are saved when the execution succeeds (a failed run saves
// none, its retry does); scopes are separate; a dedupe-only run does not
// touch the workflow state; test executions see and save no keys; expired
// keys are pruned and come through again.
func TestDedupe(t *testing.T) {
	st, url := storetest.SetupURL(t)
	ctx := context.Background()
	super, err := pgx.Connect(ctx, storetest.WithUser(t, url, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	e := newEnv(t, st, 2, runner.WorkerConfig{Lease: 2 * time.Second, PollInterval: 50 * time.Millisecond})

	dedupe := node("d", "core.dedupe@1", `{"key":"{{ json.id }}"}`, "")
	gate := node("g", "test.gate@1", "", "")
	wfID, v := e.deploy(wf(trigger+","+dedupe+","+gate, conn("t", "main", "d", "main")+","+conn("d", "main", "g", "main")))
	passed := func(input string) ([]string, string) {
		t.Helper()
		id := e.start(wfID, v, input)
		ex := e.wait(id)
		var out []string
		for _, it := range e.output(id, "d", "main") {
			out = append(out, string(it["id"].(json.Number)))
		}
		return out, ex.Status
	}

	// First run: everything new, the in-run duplicate dropped.
	e.gate.Store(true)
	if got, status := passed(`[{"id":1},{"id":2},{"id":1}]`); status != "succeeded" || len(got) != 2 || got[0] != "1" || got[1] != "2" {
		t.Fatalf("first run %s: %v", status, got)
	}
	// Second run: 1 and 2 are seen.
	if got, status := passed(`[{"id":2},{"id":3},{"id":1}]`); status != "succeeded" || len(got) != 1 || got[0] != "3" {
		t.Fatalf("second run %s: %v", status, got)
	}
	if ws, _ := st.WorkflowState(ctx, e.tenant, wfID); ws.Version != 0 {
		t.Errorf("a dedupe-only run saved workflow state: %+v", ws)
	}

	// A failed run saves no keys; its retry does.
	e.gate.Store(false)
	id := e.start(wfID, v, `[{"id":4}]`)
	if ex := e.wait(id); ex.Status != "failed" {
		t.Fatalf("gated run %s", ex.Status)
	}
	e.gate.Store(true)
	if got, _ := passed(`[{"id":4},{"id":5}]`); len(got) != 2 {
		t.Fatalf("after a failed run, 4 must come through again: %v", got)
	}
	e.gate.Store(false)
	id = e.start(wfID, v, `[{"id":6}]`)
	if ex := e.wait(id); ex.Status != "failed" {
		t.Fatalf("gated run %s", ex.Status)
	}
	e.gate.Store(true)
	retry, err := e.engine.Retry(ctx, e.tenant, id, "g")
	if err != nil {
		t.Fatal(err)
	}
	if ex := e.wait(retry); ex.Status != "succeeded" {
		t.Fatalf("retry %s: %s", ex.Status, ex.Error)
	}
	if got, _ := passed(`[{"id":6}]`); len(got) != 0 {
		t.Errorf("the retry did not save the carried-over key: %v", got)
	}

	// Scopes are separate sets; string keys work; null keys fail the node.
	scoped, sv := e.deploy(wf(trigger+","+node("a", "core.dedupe@1", `{"key":"{{ json.id }}","scope":"a"}`, "")+","+
		node("b", "core.dedupe@1", `{"key":"{{ json.id }}","scope":"b","ttlDays":1}`, ""),
		conn("t", "main", "a", "main")+","+conn("a", "main", "b", "main")))
	for range 2 {
		id = e.start(scoped, sv, `[{"id":"x"}]`)
		if ex := e.wait(id); ex.Status != "succeeded" {
			t.Fatalf("scoped run %s: %s", ex.Status, ex.Error)
		}
	}
	if out := e.output(id, "a", "main"); len(out) != 0 {
		t.Errorf("scope a let a seen key through: %v", out)
	}
	id = e.start(scoped, sv, `[{"other":1}]`)
	if ex := e.wait(id); ex.Status != "failed" {
		t.Errorf("null key: %s", ex.Status)
	}

	// Test executions see no saved keys and save none.
	testID, err := e.engine.Start(ctx, runner.StartRequest{TenantID: e.tenant, WorkflowID: wfID, VersionID: v, Mode: "test",
		Input: json.RawMessage(`[{"id":1},{"id":99}]`)})
	if err != nil {
		t.Fatal(err)
	}
	if ex := e.wait(testID); ex.Status != "succeeded" || len(e.output(testID, "d", "main")) != 2 {
		t.Fatalf("test run %s: %v", ex.Status, e.output(testID, "d", "main"))
	}
	if got, _ := passed(`[{"id":99}]`); len(got) != 1 {
		t.Errorf("a test run saved key 99: %v", got)
	}

	// Expired keys are pruned and come through again.
	if _, err := super.Exec(ctx, "UPDATE workflow_seen_keys SET expires_at = now() - interval '1 second' WHERE workflow_id = $1", wfID); err != nil {
		t.Fatal(err)
	}
	if got, _ := passed(`[{"id":1}]`); len(got) != 1 {
		t.Errorf("an expired key was still seen: %v", got)
	}
	if _, err := super.Exec(ctx, "UPDATE workflow_seen_keys SET expires_at = now() - interval '1 second' WHERE workflow_id = $1", wfID); err != nil {
		t.Fatal(err)
	}
	if n, err := st.PruneSeenKeys(ctx, 1000); err != nil || n == 0 {
		t.Errorf("prune: %d %v", n, err)
	}
	var left int
	if err := super.QueryRow(ctx, "SELECT count(*) FROM workflow_seen_keys WHERE workflow_id = $1", wfID).Scan(&left); err != nil || left != 0 {
		t.Errorf("left after prune: %d %v", left, err)
	}
}
