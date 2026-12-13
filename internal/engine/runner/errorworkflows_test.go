package runner_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
	trig "cocon.xebi.io/internal/trigger"
	"cocon.xebi.io/internal/workflow"
)

// TestErrorWorkflows: a failed execution starts its error workflow once with
// the failure's details; cancelled executions and failing error runs do
// not; a broken setting is recorded and not retried (ADR 0024).
func TestErrorWorkflows(t *testing.T) {
	st := storetest.Setup(t)
	ctx := context.Background()
	e := newEnv(t, st, 2, runner.WorkerConfig{Lease: 2 * time.Second, PollInterval: 50 * time.Millisecond})
	sched := runner.NewScheduler(e.engine, time.Second, e.log)
	e.engine.SetPublicURL("https://flows.example.com")

	withSettings := func(def, settings string) string {
		return strings.Replace(def, `"settings":{}`, `"settings":`+settings, 1)
	}
	errTrigger := `{"id":"et","name":"et","type":"core.errorTrigger@1","settings":{}}`
	// The error workflow fails itself and names itself as error workflow:
	// error runs must not trigger again.
	handler, hv := e.publish(func(self uuid.UUID) string {
		return withSettings(wf(errTrigger+","+node("copy", "core.set@1", `{"fields":{"failed":"{{ json.execution.id }}"}}`, "")+","+
			node("boom", "test.fail@1", "", ""),
			conn("et", "main", "copy", "main")+","+conn("copy", "main", "boom", "main")), `{"errorWorkflow":"`+self.String()+`"}`)
	})

	failingDef := func(target uuid.UUID) string {
		return withSettings(wf(trigger+","+node("bad", "test.fail@1", "", ""), conn("t", "main", "bad", "main")),
			`{"errorWorkflow":"`+target.String()+`"}`)
	}
	src, sv := e.publish(func(uuid.UUID) string { return failingDef(handler) })
	failed := e.start(src, sv, `{}`)
	if ex := e.wait(failed); ex.Status != "failed" {
		t.Fatalf("source: %s", ex.Status)
	}
	sched.Tick(ctx)
	sched.Tick(ctx) // a second tick must not start it again
	tr, err := st.ErrorTriggerOf(ctx, e.tenant, failed)
	if err != nil || tr == nil || tr.ErrorExecutionID == nil || tr.Pending || tr.Failure != "" {
		t.Fatalf("error trigger: %+v %v", tr, err)
	}
	errRun := *tr.ErrorExecutionID
	ex := e.wait(errRun)
	if ex.Mode != "error" || ex.WorkflowID != handler || ex.VersionID != hv || ex.Status != "failed" {
		t.Fatalf("error run: mode %s workflow %s status %s", ex.Mode, ex.WorkflowID, ex.Status)
	}
	item := e.output(errRun, "et", "main")
	if len(item) != 1 {
		t.Fatalf("trigger items %v", item)
	}
	exec, _ := item[0]["execution"].(map[string]any)
	if exec["id"] != failed.String() || exec["lastNodeExecuted"] != "bad" || exec["mode"] != "manual" ||
		exec["url"] != "https://flows.example.com/v1/executions/"+failed.String() || exec["error"] == nil {
		t.Errorf("execution details %v", exec)
	}
	if wfInfo, _ := item[0]["workflow"].(map[string]any); wfInfo["id"] != src.String() {
		t.Errorf("workflow details %v", item[0]["workflow"])
	}
	if out := e.output(errRun, "copy", "main"); len(out) != 1 || out[0]["failed"] != failed.String() {
		t.Errorf("expression on the error item: %v", out)
	}
	sched.Tick(ctx)
	if tr, _ := st.ErrorTriggerOf(ctx, e.tenant, errRun); tr != nil {
		t.Errorf("a failed error run triggered again: %+v", tr)
	}

	// Cancelled executions do not trigger.
	holdDef := withSettings(wf(trigger+","+node("hold", "core.wait@1", `{"mode":"resume"}`, ""), conn("t", "main", "hold", "main")),
		`{"errorWorkflow":"`+handler.String()+`"}`)
	hw, hwv := e.deploy(holdDef)
	c := e.start(hw, hwv, `{}`)
	waitStatus(t, st, e.tenant, c, "waiting")
	if err := e.engine.Cancel(ctx, e.tenant, c); err != nil {
		t.Fatal(err)
	}
	e.wait(c)
	if tr, _ := st.ErrorTriggerOf(ctx, e.tenant, c); tr != nil {
		t.Errorf("cancelled execution triggered: %+v", tr)
	}

	// Broken settings are recorded once: unknown, unpublished, other project,
	// no error trigger.
	otherDef, _ := workflow.Parse([]byte(wf(errTrigger, "")))
	ow, err := st.CreateWorkflowDraft(ctx, e.tenant, storetest.Project(t, st, e.tenant, "other"), otherDef, uuid.Nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.Publish(ctx, e.tenant, ow.ID, 1, otherDef, "", uuid.Nil, trig.Set{}); err != nil {
		t.Fatal(err)
	}
	other := ow.ID
	unpublished := uuid.Must(uuid.NewV7())
	if err := st.CreateWorkflow(ctx, e.tenant, e.project, unpublished, "draft only"); err != nil {
		t.Fatal(err)
	}
	noTrigger, _ := e.publish(func(uuid.UUID) string { return wf(trigger, "") })
	for name, target := range map[string]uuid.UUID{"not found": uuid.Must(uuid.NewV7()), "not published": unpublished,
		"in another project": other, "no error trigger": noTrigger} {
		w, v := e.deploy(failingDef(target))
		id := e.start(w, v, `{}`)
		e.wait(id)
		sched.Tick(ctx)
		tr, err := st.ErrorTriggerOf(ctx, e.tenant, id)
		if err != nil || tr == nil || tr.Pending || tr.ErrorExecutionID != nil || !strings.Contains(tr.Failure, name) {
			t.Errorf("%s: %+v %v", name, tr, err)
		}
	}
	if due, err := st.DueErrorTriggers(ctx, 10); err != nil || len(due) != 0 {
		t.Errorf("pending after failures: %v %v", due, err)
	}
}

// waitStatus polls until the execution has the status.
func waitStatus(t *testing.T, st *store.Store, tenant, id uuid.UUID, status string) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		ex, err := st.Execution(context.Background(), tenant, id)
		if err != nil {
			t.Fatal(err)
		}
		if ex.Status == status {
			return
		}
		if !store.Live(ex.Status) {
			t.Fatalf("execution %s is %s, want %s", id, ex.Status, status)
		}
	}
	t.Fatalf("execution %s did not become %s", id, status)
}

// publish creates a workflow in the env's project and publishes the
// definition def builds from the workflow's ID (so it can name itself).
func (e *env) publish(def func(self uuid.UUID) string) (uuid.UUID, string) {
	e.t.Helper()
	ctx := context.Background()
	d0, err := workflow.Parse([]byte(def(uuid.Nil)))
	if err != nil {
		e.t.Fatal(err)
	}
	w, err := e.st.CreateWorkflowDraft(ctx, e.tenant, e.project, d0, uuid.Nil)
	if err != nil {
		e.t.Fatal(err)
	}
	d, err := workflow.Parse([]byte(def(w.ID)))
	if err != nil {
		e.t.Fatal(err)
	}
	v, _, err := e.st.Publish(ctx, e.tenant, w.ID, 1, d, "", uuid.Nil, trig.Set{})
	if err != nil {
		e.t.Fatal(err)
	}
	return w.ID, v
}
