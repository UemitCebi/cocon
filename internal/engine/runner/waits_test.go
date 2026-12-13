package runner_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/store/storetest"
)

// TestDurableWaits: long waits suspend runs (no worker held), the scheduler
// wakes them, approvals resume through the store, timeouts reject, and
// cancellation ends a waiting execution.
func TestDurableWaits(t *testing.T) {
	st, url := storetest.SetupURL(t)
	ctx := context.Background()
	super, err := pgx.Connect(ctx, storetest.WithUser(t, url, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	e := newEnv(t, st, 2, runner.WorkerConfig{Lease: 2 * time.Second, PollInterval: 50 * time.Millisecond})
	sched := runner.NewScheduler(e.engine, time.Second, e.log)
	e.engine.SetPublicURL("https://flows.example.com/")

	waitFor := func(id uuid.UUID, status string) sqlcgen.Execution {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			ex, err := st.Execution(ctx, e.tenant, id)
			if err != nil {
				t.Fatal(err)
			}
			if ex.Status == status {
				return ex
			}
			if !store.Live(ex.Status) {
				t.Fatalf("execution %s is %s, want %s (error %s)", id, ex.Status, status, ex.Error)
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("execution %s did not become %s", id, status)
		return sqlcgen.Execution{}
	}
	makeDue := func(id uuid.UUID) {
		t.Helper()
		if _, err := super.Exec(ctx, "UPDATE node_runs SET available_at = now() - interval '1 second' WHERE execution_id = $1 AND status = 'waiting'", id); err != nil {
			t.Fatal(err)
		}
	}
	running := func() int {
		t.Helper()
		var n int
		if err := super.QueryRow(ctx, "SELECT count(*) FROM node_runs WHERE tenant_id = $1 AND status = 'running'", e.tenant).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// An hour-long wait: the run waits, the execution waits, no run holds a
	// worker; the timer wakes it and the execution finishes.
	wfID, v := e.deploy(wf(trigger+","+node("w", "core.wait@1", `{"seconds":3600}`, "")+","+node("after", "core.noop@1", "", ""),
		conn("t", "main", "w", "main")+","+conn("w", "main", "after", "main")))
	id := e.start(wfID, v, `{"n":1}`)
	waitFor(id, "waiting")
	if nr := e.nodeRun(id, "w"); nr.Status != "waiting" || nr.Resumable || nr.AvailableAt.Before(time.Now().Add(59*time.Minute)) {
		t.Fatalf("wait run = %s resumable=%v until %s", nr.Status, nr.Resumable, nr.AvailableAt)
	}
	if n := running(); n != 0 {
		t.Errorf("%d runs hold a worker while waiting", n)
	}
	sched.Tick(ctx) // not due: nothing happens
	if ex, _ := st.Execution(ctx, e.tenant, id); ex.Status != "waiting" {
		t.Fatalf("woke early: %s", ex.Status)
	}
	makeDue(id)
	sched.Tick(ctx)
	waitFor(id, "succeeded")
	if out := e.output(id, "after", "main"); len(out) != 1 || out[0]["n"] != json.Number("1") {
		t.Errorf("after the wait: %v", out)
	}
	if nr := e.nodeRun(id, "w"); !strings.Contains(string(nr.Resume), `"reason": "timer"`) {
		t.Errorf("resume record %s", nr.Resume)
	}

	// Approval: resumed with approved = true takes "approved", a timeout
	// takes "rejected".
	approvalWF, av := e.deploy(wf(trigger+","+node("ok", "core.approval@1", `{"timeout":"1h"}`, "")+","+
		node("yes", "core.set@1", `{"fields":{"decision":"yes"}}`, "")+","+node("no", "core.set@1", `{"fields":{"decision":"no"}}`, ""),
		conn("t", "main", "ok", "main")+","+conn("ok", "approved", "yes", "main")+","+conn("ok", "rejected", "no", "main")))
	a1, a2 := e.start(approvalWF, av, `{}`), e.start(approvalWF, av, `{}`)
	waitFor(a1, "waiting")
	waitFor(a2, "waiting")
	if _, err := st.Resume(ctx, store.ResumeRequest{TenantID: e.tenant, ExecutionID: a1, NodeID: "nope"}); !errors.Is(err, store.ErrNotWaiting) {
		t.Errorf("unknown node: %v", err)
	}
	other := storetest.Tenant(t, st, "other-"+uuid.NewString()[:8])
	if _, err := st.Resume(ctx, store.ResumeRequest{TenantID: other, ExecutionID: a1}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("other tenant: %v", err)
	}
	woke, err := st.Resume(ctx, store.ResumeRequest{TenantID: e.tenant, ExecutionID: a1, Data: json.RawMessage(`{"approved":true,"comment":"fine"}`), By: "u1"})
	if err != nil || woke != "ok" {
		t.Fatalf("resume: %q %v", woke, err)
	}
	waitFor(a1, "succeeded")
	if out := e.output(a1, "yes", "main"); len(out) != 1 || out[0]["decision"] != "yes" || out[0]["comment"] != "fine" || out[0]["by"] != "u1" {
		t.Errorf("approved: %v", out)
	}
	if e.nodeRun(a1, "no").Status != "skipped" {
		t.Error("the rejected branch must be skipped")
	}
	if _, err := st.Resume(ctx, store.ResumeRequest{TenantID: e.tenant, ExecutionID: a1}); !errors.Is(err, store.ErrNotWaiting) {
		t.Errorf("second resume: %v", err)
	}
	makeDue(a2)
	sched.Tick(ctx)
	waitFor(a2, "succeeded")
	if out := e.output(a2, "no", "main"); len(out) != 1 || out[0]["timedOut"] != true {
		t.Errorf("timeout: %v", out)
	}

	// execution.resumeUrl is known before the wait, and its token resolves
	// the execution's tenant; cancelling a waiting execution cancels it.
	urlWF, uv := e.deploy(wf(trigger+","+node("link", "core.set@1", `{"fields":{"url":"{{ execution.resumeUrl }}"}}`, "")+","+
		node("hold", "core.wait@1", `{"mode":"resume"}`, ""),
		conn("t", "main", "link", "main")+","+conn("link", "main", "hold", "main")))
	c := e.start(urlWF, uv, `{}`)
	waitFor(c, "waiting")
	link, _ := e.output(c, "link", "main")[0]["url"].(string)
	prefix := "https://flows.example.com/v1/resume/" + c.String() + "/"
	if !strings.HasPrefix(link, prefix) {
		t.Fatalf("resumeUrl = %q", link)
	}
	token := strings.TrimPrefix(link, prefix)
	if tenant, err := st.ResumeTenant(ctx, c, token); err != nil || tenant != e.tenant {
		t.Errorf("token: %v %v", tenant, err)
	}
	if _, err := st.ResumeTenant(ctx, c, token+"x"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("wrong token: %v", err)
	}
	if err := e.engine.Cancel(ctx, e.tenant, c); err != nil {
		t.Fatal(err)
	}
	waitFor(c, "cancelled")
	if nr := e.nodeRun(c, "hold"); nr.Status != "cancelled" {
		t.Errorf("waiting run after cancel: %s", nr.Status)
	}
	if _, err := st.Resume(ctx, store.ResumeRequest{TenantID: e.tenant, ExecutionID: c}); !errors.Is(err, store.ErrNotWaiting) {
		t.Errorf("resume after cancel: %v", err)
	}
}
