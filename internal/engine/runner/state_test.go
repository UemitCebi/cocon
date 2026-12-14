package runner_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
)

// TestWorkflowState (ADR 0032): core.setState stages changes that are saved
// only when the execution succeeds; expressions read the snapshot; max
// never moves back; a failed execution saves nothing and its retry does; a
// concurrent change makes the later save fail with state_conflict; test
// executions read a given snapshot and never save.
func TestWorkflowState(t *testing.T) {
	st, url := storetest.SetupURL(t)
	ctx := context.Background()
	super, err := pgx.Connect(ctx, storetest.WithUser(t, url, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	e := newEnv(t, st, 2, runner.WorkerConfig{Lease: 2 * time.Second, PollInterval: 50 * time.Millisecond})
	sched := runner.NewScheduler(e.engine, time.Second, e.log)

	state := func(wf uuid.UUID) store.WorkflowState {
		t.Helper()
		ws, err := st.WorkflowState(ctx, e.tenant, wf)
		if err != nil {
			t.Fatal(err)
		}
		return ws
	}
	decode := func(raw []byte) map[string]any {
		t.Helper()
		var m map[string]any
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return m
	}

	// t -> setState (max since, set last) -> echo (reads the snapshot).
	setState := node("s", "core.setState@1", `{"max":{"since":"{{ json.updated }}"},"set":{"last":"{{ json.id }}"}}`, "")
	echo := node("echo", "core.set@1", `{"fields":{"prev":"{{ state.since }}"}}`, "")
	syncWF, sv := e.deploy(wf(trigger+","+setState+","+echo, conn("t", "main", "s", "main")+","+conn("s", "main", "echo", "main")))

	if ws := state(syncWF); ws.Version != 0 || string(ws.State) != "{}" {
		t.Fatalf("initial state %+v", ws)
	}
	id := e.start(syncWF, sv, `[{"id":1,"updated":"2026-01-02T00:00:00Z"},{"id":2,"updated":"2026-01-03T10:00:00+02:00"},{"id":3,"updated":"2026-01-01T00:00:00Z"}]`)
	ex := e.wait(id)
	if ex.Status != "succeeded" {
		t.Fatalf("first run %s: %s", ex.Status, ex.Error)
	}
	ws := state(syncWF)
	if got := decode(ws.State); ws.Version != 1 || got["since"] != "2026-01-03T10:00:00+02:00" || got["last"] != json.Number("3") {
		t.Fatalf("after first run: %+v %s", ws, ws.State)
	}
	if ws.ExecutionID == nil || *ws.ExecutionID != id || string(ex.StateAfter) == "" {
		t.Errorf("saved by %v, stateAfter %s", ws.ExecutionID, ex.StateAfter)
	}
	if out := e.output(id, "echo", "main"); len(out) != 3 || out[0]["prev"] != nil || out[0]["id"] != json.Number("1") {
		t.Errorf("first run reads an empty snapshot and passes items through: %v", out)
	}

	// An older timestamp does not move the watermark back; set still writes.
	id = e.start(syncWF, sv, `{"id":4,"updated":"2026-01-03T07:59:59Z"}`)
	if ex := e.wait(id); ex.Status != "succeeded" {
		t.Fatalf("second run %s: %s", ex.Status, ex.Error)
	}
	if out := e.output(id, "echo", "main"); len(out) != 1 || out[0]["prev"] != "2026-01-03T10:00:00+02:00" {
		t.Errorf("second run reads the saved state: %v", out)
	}
	if got := decode(state(syncWF).State); got["since"] != "2026-01-03T10:00:00+02:00" || got["last"] != json.Number("4") {
		t.Errorf("after an older item: %v", got)
	}

	// No input items: the node is skipped and nothing changes.
	before := state(syncWF).Version
	id = e.start(syncWF, sv, `[]`)
	if ex := e.wait(id); ex.Status != "succeeded" || len(ex.StateAfter) != 0 {
		t.Fatalf("empty run %s, stateAfter %s", ex.Status, ex.StateAfter)
	}
	if state(syncWF).Version != before {
		t.Error("an empty run must not save state")
	}

	// A later failure saves nothing; the retry from the failed node carries
	// the staged changes over and saves them.
	e.gate.Store(false)
	failWF, fv := e.deploy(wf(trigger+","+node("s", "core.setState@1", `{"set":{"cursor":"{{ json.c }}"}}`, "")+","+node("g", "test.gate@1", "", ""),
		conn("t", "main", "s", "main")+","+conn("s", "main", "g", "main")))
	id = e.start(failWF, fv, `{"c":"abc"}`)
	if ex := e.wait(id); ex.Status != "failed" || len(ex.StateAfter) != 0 {
		t.Fatalf("failing run %s, stateAfter %s", ex.Status, ex.StateAfter)
	}
	if ws := state(failWF); ws.Version != 0 {
		t.Fatalf("a failed execution saved state: %+v", ws)
	}
	e.gate.Store(true)
	retry, err := e.engine.Retry(ctx, e.tenant, id, "g")
	if err != nil {
		t.Fatal(err)
	}
	if ex := e.wait(retry); ex.Status != "succeeded" {
		t.Fatalf("retry %s: %s", ex.Status, ex.Error)
	}
	if got := decode(state(failWF).State); got["cursor"] != "abc" {
		t.Errorf("retry did not save the carried-over change: %v", got)
	}

	// Conflict: a person changes the state while an execution waits; the
	// execution then fails with state_conflict and the person's state stays.
	waitWF, wv := e.deploy(wf(trigger+","+node("w", "core.wait@1", `{"seconds":3600}`, "")+","+node("s", "core.setState@1", `{"set":{"k":"run"}}`, ""),
		conn("t", "main", "w", "main")+","+conn("w", "main", "s", "main")))
	id = e.start(waitWF, wv, `{}`)
	deadline := time.Now().Add(10 * time.Second)
	for {
		ex, err := st.Execution(ctx, e.tenant, id)
		if err != nil {
			t.Fatal(err)
		}
		if ex.Status == "waiting" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("execution is %s, want waiting", ex.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	user := uuid.New()
	if _, err := st.PutWorkflowState(ctx, e.tenant, waitWF, user, map[string]any{"k": "person"}); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, "UPDATE node_runs SET available_at = now() - interval '1 second' WHERE execution_id = $1 AND status = 'waiting'", id); err != nil {
		t.Fatal(err)
	}
	sched.Tick(ctx)
	ex = e.wait(id)
	for ex.Status == "waiting" {
		time.Sleep(20 * time.Millisecond)
		ex = e.wait(id)
	}
	if ex.Status != "failed" || !strings.Contains(string(ex.Error), store.CodeStateConflict) {
		t.Fatalf("conflicting run %s: %s", ex.Status, ex.Error)
	}
	if ws := state(waitWF); decode(ws.State)["k"] != "person" || ws.UpdatedBy == nil || *ws.UpdatedBy != user {
		t.Errorf("the person's state was overwritten: %+v %s", ws, ws.State)
	}

	// max over values of different kinds fails the node.
	mixWF, mv := e.deploy(wf(trigger+","+node("s", "core.setState@1", `{"max":{"m":"{{ json.v }}"}}`, ""), conn("t", "main", "s", "main")))
	id = e.start(mixWF, mv, `[{"v":1},{"v":"a"}]`)
	if ex := e.wait(id); ex.Status != "failed" || !strings.Contains(string(e.nodeRun(id, "s").Error), "different kinds") {
		t.Errorf("mixed kinds: %s %s", ex.Status, e.nodeRun(id, "s").Error)
	}
	// Invalid keys fail the node.
	keyWF, kv := e.deploy(wf(trigger+","+node("s", "core.setState@1", `{"set":{"a-b":1}}`, ""), conn("t", "main", "s", "main")))
	id = e.start(keyWF, kv, `{}`)
	if ex := e.wait(id); ex.Status != "failed" || !strings.Contains(string(e.nodeRun(id, "s").Error), "state key") {
		t.Errorf("invalid key: %s %s", ex.Status, e.nodeRun(id, "s").Error)
	}

	// Test executions read the given snapshot and never save.
	testID, err := e.engine.Start(ctx, runner.StartRequest{TenantID: e.tenant, WorkflowID: syncWF, VersionID: sv, Mode: "test",
		Input: json.RawMessage(`{"id":9,"updated":"2030-01-01T00:00:00Z"}`), State: json.RawMessage(`{"since":"2029-12-31T00:00:00Z"}`)})
	if err != nil {
		t.Fatal(err)
	}
	ex = e.wait(testID)
	if ex.Status != "succeeded" {
		t.Fatalf("test run %s: %s", ex.Status, ex.Error)
	}
	if out := e.output(testID, "echo", "main"); len(out) != 1 || out[0]["prev"] != "2029-12-31T00:00:00Z" {
		t.Errorf("test run reads the given snapshot: %v", out)
	}
	if got := decode(ex.StateAfter); got["since"] != "2030-01-01T00:00:00Z" || got["last"] != json.Number("9") {
		t.Errorf("test run stateAfter %s", ex.StateAfter)
	}
	if got := decode(state(syncWF).State); got["since"] != "2026-01-03T10:00:00+02:00" {
		t.Errorf("a test run saved state: %v", got)
	}
}
