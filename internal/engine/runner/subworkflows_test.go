package runner_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/workflow"
)

// TestSubWorkflows: Execute Sub-Workflow runs published workflows of the
// same project once or per item, waits durably for them, fails with a
// failed child, refuses invalid targets and deep nesting, and cancels its
// children with the parent (ADR 0024).
func TestSubWorkflows(t *testing.T) {
	st := storetest.Setup(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	e := newEnv(t, st, 3, runner.WorkerConfig{Lease: 2 * time.Second, PollInterval: 20 * time.Millisecond})
	go func() { _ = runner.NewScheduler(e.engine, 50*time.Millisecond, e.log).Run(ctx) }()

	called := `{"id":"in","name":"in","type":"core.workflowTrigger@1","settings":{}}`
	child, _ := e.publish(func(uuid.UUID) string {
		return wf(called+","+node("double", "core.set@1", `{"fields":{"doubled":"{{ json.n * 2 }}"}}`, ""), conn("in", "main", "double", "main"))
	})
	parent := func(params string) (uuid.UUID, string) {
		return e.publish(func(uuid.UUID) string {
			return wf(trigger+","+node("sub", "core.executeWorkflow@1", params, "")+","+node("after", "core.noop@1", "", ""),
				conn("t", "main", "sub", "main")+","+conn("sub", "main", "after", "main"))
		})
	}

	t.Run("once", func(t *testing.T) {
		w, v := parent(`{"workflowId":"` + child.String() + `"}`)
		id := e.start(w, v, `[{"n":1},{"n":2}]`)
		waitStatus(t, st, e.tenant, id, "succeeded")
		out := e.output(id, "after", "main")
		if len(out) != 2 || out[0]["doubled"] != json.Number("2") || out[1]["doubled"] != json.Number("4") {
			t.Errorf("output %v", out)
		}
		if nr := e.nodeRun(id, "sub"); !strings.Contains(string(nr.Resume), `"children"`) {
			t.Errorf("resume %s", nr.Resume)
		}
	})

	t.Run("per item", func(t *testing.T) {
		w, v := parent(`{"workflowId":"` + child.String() + `","mode":"perItem"}`)
		id := e.start(w, v, `[{"n":1},{"n":2},{"n":3}]`)
		waitStatus(t, st, e.tenant, id, "succeeded")
		out := e.output(id, "after", "main")
		if len(out) != 3 || out[2]["doubled"] != json.Number("6") {
			t.Errorf("output %v", out)
		}
	})

	t.Run("children that finish while starting", func(t *testing.T) {
		instant, _ := e.publish(func(uuid.UUID) string { return wf(called, "") })
		w, v := parent(`{"workflowId":"` + instant.String() + `","mode":"perItem"}`)
		id := e.start(w, v, `[{"n":1},{"n":2},{"n":3}]`)
		waitStatus(t, st, e.tenant, id, "succeeded")
		if out := e.output(id, "after", "main"); len(out) != 3 || out[1]["n"] != json.Number("2") {
			t.Errorf("output %v", out)
		}
	})

	t.Run("no wait", func(t *testing.T) {
		w, v := parent(`{"workflowId":"` + child.String() + `","mode":"perItem","wait":false}`)
		id := e.start(w, v, `[{"n":1},{"n":2}]`)
		waitStatus(t, st, e.tenant, id, "succeeded")
		out := e.output(id, "after", "main")
		if len(out) != 2 {
			t.Fatalf("output %v", out)
		}
		cid, err := uuid.Parse(out[0]["executionId"].(string))
		if err != nil {
			t.Fatal(err)
		}
		waitStatus(t, st, e.tenant, cid, "succeeded")
		if ex, _ := st.Execution(ctx, e.tenant, cid); ex.Mode != "subworkflow" || ex.Depth != 1 || ex.ParentRunID.Valid {
			t.Errorf("child mode %s depth %d parent %v", ex.Mode, ex.Depth, ex.ParentRunID)
		}
	})

	t.Run("failed child", func(t *testing.T) {
		bad, _ := e.publish(func(uuid.UUID) string {
			return wf(called+","+node("bad", "test.fail@1", "", ""), conn("in", "main", "bad", "main"))
		})
		w, v := parent(`{"workflowId":"` + bad.String() + `"}`)
		id := e.start(w, v, `{}`)
		waitStatus(t, st, e.tenant, id, "failed")
		if nr := e.nodeRun(id, "sub"); !strings.Contains(string(nr.Error), "failed: boom") {
			t.Errorf("error %s", nr.Error)
		}
	})

	t.Run("invalid targets", func(t *testing.T) {
		otherDef, _ := workflow.Parse([]byte(wf(called, "")))
		ow, err := st.CreateWorkflowDraft(ctx, e.tenant, storetest.Project(t, st, e.tenant, "elsewhere"), otherDef, uuid.Nil)
		if err != nil {
			t.Fatal(err)
		}
		unpublished, err := st.CreateWorkflowDraft(ctx, e.tenant, e.project, otherDef, uuid.Nil)
		if err != nil {
			t.Fatal(err)
		}
		noTrigger, _ := e.publish(func(uuid.UUID) string { return wf(trigger, "") })
		for name, target := range map[string]uuid.UUID{"not found": uuid.Must(uuid.NewV7()), "not found in this project": ow.ID,
			"not published": unpublished.ID, "no 'When Called": noTrigger} {
			w, v := parent(`{"workflowId":"` + target.String() + `"}`)
			id := e.start(w, v, `{}`)
			waitStatus(t, st, e.tenant, id, "failed")
			if nr := e.nodeRun(id, "sub"); !strings.Contains(string(nr.Error), name) {
				t.Errorf("%s: %s", name, nr.Error)
			}
		}
	})

	t.Run("depth", func(t *testing.T) {
		w, v := e.publish(func(self uuid.UUID) string {
			return wf(trigger+","+called+","+node("again", "core.executeWorkflow@1", `{"workflowId":"`+self.String()+`"}`, ""),
				conn("t", "main", "again", "main")+","+conn("in", "main", "again", "main"))
		})
		id := e.start(w, v, `{}`)
		waitStatus(t, st, e.tenant, id, "failed")
		if nr := e.nodeRun(id, "again"); !strings.Contains(string(nr.Error), "deeper than 10") {
			t.Errorf("error %s", nr.Error)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		hold, _ := e.publish(func(uuid.UUID) string {
			return wf(called+","+node("hold", "core.wait@1", `{"mode":"resume"}`, ""), conn("in", "main", "hold", "main"))
		})
		w, v := parent(`{"workflowId":"` + hold.String() + `","mode":"perItem"}`)
		id := e.start(w, v, `[{},{}]`)
		waitStatus(t, st, e.tenant, id, "waiting")
		kids, err := st.LiveChildren(ctx, e.tenant, id)
		if err != nil || len(kids) != 2 {
			t.Fatalf("children %v %v", kids, err)
		}
		for _, k := range kids {
			waitStatus(t, st, e.tenant, k, "waiting")
		}
		if err := e.engine.Cancel(ctx, e.tenant, id); err != nil {
			t.Fatal(err)
		}
		waitStatus(t, st, e.tenant, id, "cancelled")
		for _, k := range kids {
			waitStatus(t, st, e.tenant, k, "cancelled")
		}
	})
}

// TestSubWorkflowChildrenAtomic: children are started in the transaction
// that completes the parent run, so a lost lease starts none.
func TestSubWorkflowChildrenAtomic(t *testing.T) {
	st := storetest.Setup(t)
	ctx := context.Background()
	e := newEnv(t, st, 0, runner.WorkerConfig{})
	w, v := e.deploy(wf(trigger, ""))
	id := e.start(w, v, `{}`)
	childID := uuid.Must(uuid.NewV7())
	claim := store.Claim{TenantID: e.tenant, ExecutionID: id, NodeRunID: uuid.Must(uuid.NewV7()), LeaseToken: uuid.Must(uuid.NewV7())}
	p := store.StartParams{ExecutionID: childID, TenantID: e.tenant, WorkflowID: w, VersionID: v, Mode: "subworkflow", TriggerNodeID: "t",
		TriggerOutput: store.Output{Port: "main", Items: json.RawMessage(`[{"json":{}}]`), Count: 1}, Depth: 1,
		Parent: &store.Parent{ExecutionID: id, RunID: claim.NodeRunID}}
	err := st.CompleteNodeRun(ctx, claim, store.Result{Wait: &store.Wait{}, Children: []store.StartParams{p}}, e.engine.Plan)
	if !errors.Is(err, store.ErrLeaseLost) {
		t.Fatalf("complete: %v", err)
	}
	if _, err := st.Execution(ctx, e.tenant, childID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("child exists after a lost lease: %v", err)
	}
}
