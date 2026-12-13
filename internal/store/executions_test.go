package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/engine/planner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/workflow/workflowtest"
)

// fixture is a tenant with a project, a saved workflow version and a planner.
type fixture struct {
	st       *store.Store
	tenant   uuid.UUID
	workflow uuid.UUID
	version  string
	graph    *graph.Graph
	loops    map[string]*loopState // test worker memory for Loop nodes (batch size 1)
}

type loopState struct{ total, acc int }

func newFixture(t *testing.T, st *store.Store, slug string, nodes []string, edges ...string) *fixture {
	t.Helper()
	ctx := context.Background()
	tenant := createTenant(t, st, slug)
	project := storetest.Project(t, st, tenant, "p")
	wf := uuid.Must(uuid.NewV7())
	if err := st.CreateWorkflow(ctx, tenant, project, wf, "wf"); err != nil {
		t.Fatal(err)
	}
	def := workflowtest.Def(nodes, edges...)
	g, err := graph.Compile(def, workflowtest.Types())
	if err != nil {
		t.Fatal(err)
	}
	version, err := st.SaveVersion(ctx, tenant, wf, def, store.VersionPublished, "", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := st.SaveVersion(ctx, tenant, wf, def, store.VersionPublished, "", "v1 again"); again != version {
		t.Fatalf("content-addressed save returned %s, want %s", again, version)
	}
	return &fixture{st: st, tenant: tenant, workflow: wf, version: version, graph: g, loops: map[string]*loopState{}}
}

func (f *fixture) plan(_ context.Context, _ store.ExecutionRef, s planner.State) ([]planner.Action, error) {
	return planner.Plan(f.graph, s), nil
}

func (f *fixture) start(t *testing.T, items int) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	err := f.st.StartExecution(context.Background(), store.StartParams{
		ExecutionID: id, TenantID: f.tenant, WorkflowID: f.workflow, VersionID: f.version, Mode: "manual",
		TriggerNodeID: f.graph.Triggers[0].ID, TriggerOutput: itemsOutput("main", items),
	}, f.plan)
	if err != nil {
		t.Fatalf("start execution: %v", err)
	}
	return id
}

func itemsOutput(port string, n int) store.Output {
	items := make([]map[string]int, n)
	for i := range items {
		items[i] = map[string]int{"i": i}
	}
	b, _ := json.Marshal(items)
	return store.Output{Port: port, Items: b, Count: n}
}

// work completes a claimed run: every output port connected in the graph
// emits as many items as the run received.
func (f *fixture) work(t *testing.T, c store.Claim) store.Result {
	t.Helper()
	nr, err := f.st.NodeRun(context.Background(), c.TenantID, c.NodeRunID)
	if err != nil {
		t.Fatal(err)
	}
	var inputs []struct{ Items int }
	_ = json.Unmarshal(nr.Inputs, &inputs)
	total := 0
	for _, in := range inputs {
		total += in.Items
	}
	n, _ := f.graph.Node(c.NodeID)
	var res store.Result
	if nr.Iteration > 0 { // Loop node: one item per iteration, then done with all continue items
		scope := nr.Scope[:max(0, strings.LastIndexByte(nr.Scope, '/'))]
		key := c.ExecutionID.String() + "/" + c.NodeID + "@" + scope
		ls := f.loops[key]
		if nr.Iteration == 1 {
			ls = &loopState{total: total}
			f.loops[key] = ls
		} else {
			ls.acc += total
		}
		if int(nr.Iteration) <= ls.total {
			res.Outputs = []store.Output{itemsOutput("loop", 1)}
		} else {
			res.Outputs = []store.Output{itemsOutput("done", ls.acc)}
			res.LoopDone = true
		}
		return res
	}
	for port := range n.Out {
		res.Outputs = append(res.Outputs, itemsOutput(port, total))
	}
	return res
}

// drain claims and completes runs until nothing is queued.
func drain(t *testing.T, st *store.Store, fixtures map[uuid.UUID]*fixture) {
	t.Helper()
	ctx := context.Background()
	for i := 0; ; i++ {
		if i > 200 {
			t.Fatal("drain did not terminate")
		}
		claims, err := st.ClaimNodeRuns(ctx, "w1", 10, time.Minute, 100, uuid.Nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(claims) == 0 {
			return
		}
		for _, c := range claims {
			f := fixtures[c.TenantID]
			if err := st.CompleteNodeRun(ctx, c, f.work(t, c), f.plan); err != nil {
				t.Fatalf("complete %s: %v", c.NodeID, err)
			}
		}
	}
}

func execStatus(t *testing.T, f *fixture, id uuid.UUID) string {
	t.Helper()
	e, err := f.st.Execution(context.Background(), f.tenant, id)
	if err != nil {
		t.Fatal(err)
	}
	return e.Status
}

func TestExecutionLifecycle(t *testing.T) {
	st := setup(t)
	ctx := context.Background()

	t.Run("runs to completion with dead path, merge and loop", func(t *testing.T) {
		f := newFixture(t, st, "life",
			[]string{"t:trigger", "a:set", "l:loop", "x:set", "m:merge", "end:noop", "unused:trigger", "dead:set"},
			"t.main>a.main", "a.main>l.main", "l.loop>x.main", "x.main>l.continue",
			"l.done>m.input1", "a.main>m.input2", "m.main>end.main", "unused.main>dead.main")
		id := f.start(t, 2)
		drain(t, st, map[uuid.UUID]*fixture{f.tenant: f})
		if got := execStatus(t, f, id); got != "succeeded" {
			t.Fatalf("execution status %s", got)
		}
		// m received 2 items from the loop's done and 2 from a.
		var mItems int
		err := st.InTenant(ctx, f.tenant, func(q *sqlcgen.Queries) error {
			o, err := q.GetNodeRunOutput(ctx, sqlcgen.GetNodeRunOutputParams{ExecutionID: id, NodeID: "m", Scope: "", Port: "main"})
			mItems = int(o.ItemCount)
			return err
		})
		if err != nil {
			t.Fatalf("load merge output: %v", err)
		}
		if mItems != 4 {
			t.Errorf("merge emitted %d items, want 4", mItems)
		}
	})

	t.Run("tenant isolation of executions", func(t *testing.T) {
		a := newFixture(t, st, "iso-a", []string{"t:trigger", "x:set"}, "t.main>x.main")
		b := newFixture(t, st, "iso-b", []string{"t:trigger", "x:set"}, "t.main>x.main")
		id := a.start(t, 1)
		if _, err := st.Execution(ctx, b.tenant, id); err == nil {
			t.Fatal("tenant b can read tenant a's execution")
		}
		// Claiming is cross-tenant by design, but data access after the claim is not.
		claims, err := st.ClaimNodeRuns(ctx, "w", 10, time.Minute, 100, uuid.Nil)
		if err != nil || len(claims) != 1 || claims[0].TenantID != a.tenant {
			t.Fatalf("claims = %+v, err %v", claims, err)
		}
		if _, err := st.NodeRun(ctx, b.tenant, claims[0].NodeRunID); err == nil {
			t.Fatal("tenant b can read tenant a's node run")
		}
		wrong := claims[0]
		wrong.TenantID = b.tenant
		if err := st.CompleteNodeRun(ctx, wrong, store.Result{}, a.plan); err == nil {
			t.Fatal("completing under the wrong tenant must fail")
		}
		if err := st.CompleteNodeRun(ctx, claims[0], a.work(t, claims[0]), a.plan); err != nil {
			t.Fatal(err)
		}
		if got := execStatus(t, a, id); got != "succeeded" {
			t.Fatalf("status %s", got)
		}
	})
}

func TestLeasesAndRecovery(t *testing.T) {
	st := setup(t)
	ctx := context.Background()

	t.Run("expired idempotent run is requeued; stale worker is fenced", func(t *testing.T) {
		f := newFixture(t, st, "fence", []string{"t:trigger", "x:set"}, "t.main>x.main")
		id := f.start(t, 1)
		stale, err := st.ClaimNodeRuns(ctx, "w-old", 1, 50*time.Millisecond, 100, uuid.Nil)
		if err != nil || len(stale) != 1 {
			t.Fatalf("claim: %v %v", stale, err)
		}
		time.Sleep(100 * time.Millisecond)
		swept, err := st.SweepExpired(ctx, 3, f.plan)
		if err != nil || len(swept) != 1 || swept[0].NewStatus != planner.StatusQueued {
			t.Fatalf("sweep = %+v, %v", swept, err)
		}
		if _, err := st.Heartbeat(ctx, stale[0], time.Minute); !errors.Is(err, store.ErrLeaseLost) {
			t.Fatalf("stale heartbeat: %v", err)
		}
		fresh, _ := st.ClaimNodeRuns(ctx, "w-new", 1, time.Minute, 100, uuid.Nil)
		if len(fresh) != 1 || fresh[0].LeaseToken == stale[0].LeaseToken {
			t.Fatalf("reclaim = %+v", fresh)
		}
		if err := st.CompleteNodeRun(ctx, stale[0], f.work(t, stale[0]), f.plan); !errors.Is(err, store.ErrLeaseLost) {
			t.Fatalf("stale complete must be fenced, got %v", err)
		}
		if err := st.CompleteNodeRun(ctx, fresh[0], f.work(t, fresh[0]), f.plan); err != nil {
			t.Fatal(err)
		}
		if got := execStatus(t, f, id); got != "succeeded" {
			t.Fatalf("status %s", got)
		}
	})

	t.Run("expired non-idempotent run is interrupted and fails the execution", func(t *testing.T) {
		f := newFixture(t, st, "interrupt", []string{"t:trigger", "h:http"}, "t.main>h.main")
		id := f.start(t, 1)
		if c, _ := st.ClaimNodeRuns(ctx, "w", 1, 50*time.Millisecond, 100, uuid.Nil); len(c) != 1 {
			t.Fatal("claim failed")
		}
		time.Sleep(100 * time.Millisecond)
		swept, err := st.SweepExpired(ctx, 3, f.plan)
		if err != nil || len(swept) != 1 || swept[0].NewStatus != planner.StatusInterrupted {
			t.Fatalf("sweep = %+v, %v", swept, err)
		}
		if got := execStatus(t, f, id); got != "failed" {
			t.Fatalf("status %s, want failed", got)
		}
	})

	t.Run("retry requeues with backoff and records the attempt", func(t *testing.T) {
		f := newFixture(t, st, "retry", []string{"t:trigger", "x:set"}, "t.main>x.main")
		f.start(t, 1)
		c, _ := st.ClaimNodeRuns(ctx, "w", 1, time.Minute, 100, uuid.Nil)
		if err := st.RetryNodeRun(ctx, c[0], time.Now().Add(time.Hour), json.RawMessage(`{"message":"503"}`)); err != nil {
			t.Fatal(err)
		}
		if again, _ := st.ClaimNodeRuns(ctx, "w", 1, time.Minute, 100, uuid.Nil); len(again) != 0 {
			t.Fatal("run must not be claimable before available_at")
		}
		nr, _ := st.NodeRun(ctx, f.tenant, c[0].NodeRunID)
		if nr.Attempt != 2 || nr.Status != "queued" || !strings.Contains(string(nr.AttemptsLog), "503") {
			t.Fatalf("after retry: attempt=%d status=%s log=%s", nr.Attempt, nr.Status, nr.AttemptsLog)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		f := newFixture(t, st, "cancel", []string{"t:trigger", "a:set", "b:set", "c:set"},
			"t.main>a.main", "t.main>b.main", "a.main>c.main")
		id := f.start(t, 1)
		c, _ := st.ClaimNodeRuns(ctx, "w", 1, time.Minute, 100, uuid.Nil) // a running, b queued
		if err := st.CancelExecution(ctx, f.tenant, id, f.plan); err != nil {
			t.Fatal(err)
		}
		cancel, err := st.Heartbeat(ctx, c[0], time.Minute)
		if err != nil || !cancel {
			t.Fatalf("heartbeat cancel=%v err=%v", cancel, err)
		}
		if got := execStatus(t, f, id); got != "running" {
			t.Fatalf("must keep running until the running node returns, got %s", got)
		}
		if err := st.CompleteNodeRun(ctx, c[0], f.work(t, c[0]), f.plan); err != nil {
			t.Fatal(err)
		}
		if got := execStatus(t, f, id); got != "cancelled" {
			t.Fatalf("status %s, want cancelled", got)
		}
		if more, _ := st.ClaimNodeRuns(ctx, "w", 10, time.Minute, 100, uuid.Nil); len(more) != 0 {
			t.Fatalf("nothing may run after cancel, got %+v", more)
		}
	})

	t.Run("cancel while a run starts to wait", func(t *testing.T) {
		// The cancel arrives while the node runs; the node then asks to
		// wait. The run must be cancelled rather than left waiting, or the
		// execution would stay live until the wait ends.
		f := newFixture(t, st, "cancelwait", []string{"t:trigger", "w:set"}, "t.main>w.main")
		id := f.start(t, 1)
		c, _ := st.ClaimNodeRuns(ctx, "w", 1, time.Minute, 100, uuid.Nil)
		if err := st.CancelExecution(ctx, f.tenant, id, f.plan); err != nil {
			t.Fatal(err)
		}
		res := f.work(t, c[0])
		res.Wait = &store.Wait{Until: time.Now().Add(time.Hour), Resumable: true}
		if err := st.CompleteNodeRun(ctx, c[0], res, f.plan); err != nil {
			t.Fatal(err)
		}
		if got := execStatus(t, f, id); got != "cancelled" {
			t.Fatalf("status %s, want cancelled", got)
		}
		if nr, _ := st.NodeRun(ctx, f.tenant, c[0].NodeRunID); nr.Status != "cancelled" {
			t.Fatalf("run status %s, want cancelled", nr.Status)
		}
	})
}

func TestClaimFairnessAndConcurrency(t *testing.T) {
	st := setup(t)
	ctx := context.Background()

	t.Run("per-tenant cap", func(t *testing.T) {
		busy := newFixture(t, st, "busy", []string{"t:trigger", "a:set", "b:set", "c:set"},
			"t.main>a.main", "t.main>b.main", "t.main>c.main")
		quiet := newFixture(t, st, "quiet", []string{"t:trigger", "x:set"}, "t.main>x.main")
		one := 1
		if err := st.SetTenantCap(ctx, busy.tenant, &one); err != nil {
			t.Fatal(err)
		}
		busy.start(t, 1)
		quiet.start(t, 1)
		claims, err := st.ClaimNodeRuns(ctx, "w", 10, time.Minute, 100, uuid.Nil)
		if err != nil {
			t.Fatal(err)
		}
		per := map[uuid.UUID]int{}
		for _, c := range claims {
			per[c.TenantID]++
		}
		if per[busy.tenant] != 1 || per[quiet.tenant] != 1 {
			t.Fatalf("claims per tenant = %v, want 1 each (busy capped at 1)", per)
		}
		if more, _ := st.ClaimNodeRuns(ctx, "w", 10, time.Minute, 100, uuid.Nil); len(more) != 0 {
			t.Fatalf("busy tenant is at its cap, got %+v", more)
		}
	})

	t.Run("tenant filter claims only that tenant's runs", func(t *testing.T) {
		mine := newFixture(t, st, "mine", []string{"t:trigger", "a:set"}, "t.main>a.main")
		other := newFixture(t, st, "other", []string{"t:trigger", "x:set"}, "t.main>x.main")
		mine.start(t, 1)
		other.start(t, 1)
		claims, err := st.ClaimNodeRuns(ctx, "w", 10, time.Minute, 100, mine.tenant)
		if err != nil {
			t.Fatal(err)
		}
		if len(claims) != 1 || claims[0].TenantID != mine.tenant {
			t.Fatalf("claims = %+v, want only tenant mine", claims)
		}
		rest, _ := st.ClaimNodeRuns(ctx, "w", 10, time.Minute, 100, uuid.Nil)
		if len(rest) != 1 || rest[0].TenantID != other.tenant {
			t.Fatalf("unfiltered claim = %+v, want the other tenant's run", rest)
		}
	})

	t.Run("concurrent branch completion schedules merge exactly once", func(t *testing.T) {
		f := newFixture(t, st, "diamond", []string{"t:trigger", "a:set", "b:set", "m:merge"},
			"t.main>a.main", "t.main>b.main", "a.main>m.input1", "b.main>m.input2")
		const runs = 25
		for i := 0; i < runs; i++ {
			id := f.start(t, 1)
			claims, err := st.ClaimNodeRuns(ctx, fmt.Sprint("w", i), 2, time.Minute, 100, uuid.Nil)
			if err != nil || len(claims) != 2 {
				t.Fatalf("claims = %v, %v", claims, err)
			}
			var wg sync.WaitGroup
			errs := make([]error, 2)
			for j, c := range claims {
				wg.Add(1)
				go func() {
					defer wg.Done()
					errs[j] = st.CompleteNodeRun(ctx, c, f.work(t, c), f.plan)
				}()
			}
			wg.Wait()
			if err := errors.Join(errs...); err != nil {
				t.Fatal(err)
			}
			merge, _ := st.ClaimNodeRuns(ctx, "w", 10, time.Minute, 100, uuid.Nil)
			if len(merge) != 1 || merge[0].NodeID != "m" {
				t.Fatalf("run %d: expected exactly one merge run, got %+v", i, merge)
			}
			if err := st.CompleteNodeRun(ctx, merge[0], f.work(t, merge[0]), f.plan); err != nil {
				t.Fatal(err)
			}
			if got := execStatus(t, f, id); got != "succeeded" {
				t.Fatalf("status %s", got)
			}
		}
	})

	t.Run("output size limit", func(t *testing.T) {
		f := newFixture(t, st, "big", []string{"t:trigger", "x:set"}, "t.main>x.main")
		f.start(t, 1)
		c, _ := st.ClaimNodeRuns(ctx, "w", 1, time.Minute, 100, uuid.Nil)
		huge := store.Output{Port: "main", Items: make(json.RawMessage, store.MaxPortBytes+1), Count: 1}
		if err := st.CompleteNodeRun(ctx, c[0], store.Result{Outputs: []store.Output{huge}}, f.plan); !errors.Is(err, store.ErrOutputTooLarge) {
			t.Fatalf("got %v, want ErrOutputTooLarge", err)
		}
	})
}

func TestQueueStats(t *testing.T) {
	st := setup(t)
	ctx := context.Background()
	f := newFixture(t, st, "qstats", []string{"t:trigger", "x:set"}, "t.main>x.main")
	other := newFixture(t, st, "qstats-other", []string{"t:trigger", "x:set"}, "t.main>x.main")
	f.start(t, 1)
	f.start(t, 1)
	other.start(t, 1)
	if c, err := st.ClaimNodeRuns(ctx, "w", 1, time.Minute, 100, f.tenant); err != nil || len(c) != 1 {
		t.Fatalf("claim: %v %v", c, err)
	}
	stats, err := st.QueueStats(ctx) // as cocon_app, without a tenant: sees all tenants
	if err != nil {
		t.Fatal(err)
	}
	byTenant := map[uuid.UUID]store.QueueStat{}
	for _, s := range stats {
		byTenant[s.TenantID] = s
	}
	if s := byTenant[f.tenant]; s.Ready != 1 || s.Running != 1 || s.Delayed != 0 || s.OldestReadySeconds < 0 {
		t.Errorf("tenant stats %+v", s)
	}
	if s := byTenant[other.tenant]; s.Ready != 1 || s.Running != 0 {
		t.Errorf("other tenant stats %+v", s)
	}
}
