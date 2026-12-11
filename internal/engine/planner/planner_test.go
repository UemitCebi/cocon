package planner_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/UemitCebi/cocon/internal/engine/graph"
	"github.com/UemitCebi/cocon/internal/engine/planner"
	"github.com/UemitCebi/cocon/internal/workflow/workflowtest"
)

// sim executes a workflow against the planner, the way workers will: start
// the trigger, run queued nodes one at a time (FIFO), apply actions, repeat.
type sim struct {
	t     *testing.T
	g     *graph.Graph
	state planner.State
	queue []planner.Enqueue
	// behaviour per node ID: output item counts for given total input items.
	// Default: every output port emits the input count.
	behave  map[string]func(in int) map[string]int
	fail    map[string]bool // node IDs whose runs fail
	trace   []string        // executed and skipped runs in order
	final   planner.Finish
	loopAcc map[planner.RunKey]int // Loop: accumulated continue items per loop instance
	lifo    bool                   // run the most recently queued node first (other worker timing)
}

func newSim(t *testing.T, nodes []string, edges ...string) *sim {
	t.Helper()
	g, err := graph.Compile(workflowtest.Def(nodes, edges...), workflowtest.Types())
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return &sim{t: t, g: g, state: planner.State{Runs: map[planner.RunKey]planner.Run{}},
		behave: map[string]func(int) map[string]int{}, fail: map[string]bool{}, loopAcc: map[planner.RunKey]int{}}
}

// run starts the execution with trigger producing items and runs it to the end.
func (s *sim) run(trigger string, items int) *sim {
	s.state.Runs[planner.RunKey{NodeID: trigger}] = planner.Run{Status: planner.StatusSucceeded, Items: map[string]int{"main": items}}
	s.trace = append(s.trace, trigger)
	s.apply()
	for steps := 0; len(s.queue) > 0; steps++ {
		if steps > 10000 {
			s.t.Fatal("simulation did not terminate")
		}
		var e planner.Enqueue
		if s.lifo {
			e = s.queue[len(s.queue)-1]
			s.queue = s.queue[:len(s.queue)-1]
		} else {
			e = s.queue[0]
			s.queue = s.queue[1:]
		}
		s.execute(e)
		s.apply()
	}
	if s.final.Status == "" {
		s.t.Fatalf("execution never finished; trace %v", s.trace)
	}
	return s
}

func (s *sim) apply() {
	actions := planner.Plan(s.g, s.state)
	// Determinism: same state, same actions.
	if again := planner.Plan(s.g, s.state); !reflect.DeepEqual(actions, again) {
		s.t.Fatalf("Plan not deterministic:\n%v\n%v", actions, again)
	}
	for _, a := range actions {
		switch a := a.(type) {
		case planner.Enqueue:
			if _, dup := s.state.Runs[a.Key]; dup {
				s.t.Fatalf("run %v enqueued twice", a.Key)
			}
			s.state.Runs[a.Key] = planner.Run{Status: planner.StatusQueued}
			s.queue = append(s.queue, a)
		case planner.Skip:
			s.state.Runs[a.Key] = planner.Run{Status: planner.StatusSkipped}
			s.trace = append(s.trace, "~"+key(a.Key))
		case planner.Finish:
			if s.final.Status != "" {
				s.t.Fatal("finished twice")
			}
			s.final = a
		}
	}
}

func (s *sim) execute(e planner.Enqueue) {
	if s.state.Cancelled {
		s.state.Runs[e.Key] = planner.Run{Status: planner.StatusCancelled}
		return
	}
	s.trace = append(s.trace, key(e.Key))
	if s.fail[e.Key.NodeID] {
		s.state.Runs[e.Key] = planner.Run{Status: planner.StatusFailed}
		return
	}
	in := 0
	for _, r := range e.Inputs {
		in += r.Items
	}
	n, _ := s.g.Node(e.Key.NodeID)
	run := planner.Run{Status: planner.StatusSucceeded, Items: map[string]int{}}
	if e.Iteration > 0 {
		// Loop node with batch size 1. Iteration 1 sees the main items; later
		// iterations see the continue items of the previous iteration.
		instance := planner.RunKey{NodeID: e.Key.NodeID, Scope: parentScope(e.Key.Scope)}
		if e.Iteration == 1 {
			s.loopAcc[instance] = 0
			s.loopAcc[planner.RunKey{NodeID: "#total:" + e.Key.NodeID, Scope: instance.Scope}] = in
		} else {
			s.loopAcc[instance] += in
		}
		total := s.loopAcc[planner.RunKey{NodeID: "#total:" + e.Key.NodeID, Scope: instance.Scope}]
		if e.Iteration <= total {
			run.Items["loop"] = 1
		} else {
			run.Items["done"] = s.loopAcc[instance]
			run.LoopDone = true
		}
		s.state.Runs[e.Key] = run
		return
	}
	out := map[string]int{}
	if f := s.behave[e.Key.NodeID]; f != nil {
		out = f(in)
	} else {
		for _, edges := range n.Out {
			for _, ed := range edges {
				out[ed.FromPort] = in
			}
		}
	}
	run.Items = out
	s.state.Runs[e.Key] = run
}

func parentScope(scope string) string {
	if i := strings.LastIndexByte(scope, '/'); i >= 0 {
		return scope[:i]
	}
	return ""
}

func key(k planner.RunKey) string {
	if k.Scope == "" {
		return k.NodeID
	}
	return k.NodeID + "@" + k.Scope
}

func (s *sim) expectTrace(want ...string) {
	s.t.Helper()
	if !slices.Equal(s.trace, want) {
		s.t.Errorf("trace\n got: %v\nwant: %v", s.trace, want)
	}
}

func (s *sim) expectFinish(want planner.ExecutionStatus) {
	s.t.Helper()
	if s.final.Status != want || s.final.Reason != "" {
		s.t.Errorf("finish = %+v, want %s", s.final, want)
	}
}

func TestLinear(t *testing.T) {
	s := newSim(t, []string{"t:trigger", "a:set", "b:set"}, "t.main>a.main", "a.main>b.main").run("t", 2)
	s.expectTrace("t", "a", "b")
	s.expectFinish(planner.ExecutionSucceeded)
}

func TestParallelBranchesAndFanIn(t *testing.T) {
	s := newSim(t, []string{"t:trigger", "a:set", "b:set", "c:set", "z:noop"},
		"t.main>a.main", "t.main>b.main", "t.main>c.main", "c.main>z.main", "a.main>z.main", "b.main>z.main")
	var zInputs []planner.InputRef
	s.behave["z"] = func(in int) map[string]int { return map[string]int{"main": in} }
	s.run("t", 1)
	s.expectTrace("t", "a", "b", "c", "z")
	s.expectFinish(planner.ExecutionSucceeded)

	// z runs once, with all three inputs in connection order (ADR 0013).
	for _, a := range planner.Plan(s.g, planner.State{Runs: map[planner.RunKey]planner.Run{
		{NodeID: "t"}: {Status: planner.StatusSucceeded, Items: map[string]int{"main": 1}},
		{NodeID: "a"}: {Status: planner.StatusSucceeded, Items: map[string]int{"main": 1}},
		{NodeID: "b"}: {Status: planner.StatusSucceeded, Items: map[string]int{"main": 0}},
		{NodeID: "c"}: {Status: planner.StatusSucceeded, Items: map[string]int{"main": 2}},
	}}) {
		if e, ok := a.(planner.Enqueue); ok && e.Key.NodeID == "z" {
			zInputs = e.Inputs
		}
	}
	var from []string
	for _, r := range zInputs {
		from = append(from, fmt.Sprintf("%s:%d", r.From.NodeID, r.Items))
	}
	if got := strings.Join(from, ","); got != "c:2,a:1,b:0" {
		t.Errorf("z inputs = %s, want c:2,a:1,b:0", got)
	}
}

func TestDeadPathSkipsAndMergeRuns(t *testing.T) {
	s := newSim(t, []string{"t:trigger", "i:if", "yes:set", "no:set", "noTail:set", "m:merge", "end:noop"},
		"t.main>i.main", "i.true>yes.main", "i.false>no.main", "no.main>noTail.main",
		"yes.main>m.input1", "noTail.main>m.input2", "m.main>end.main")
	s.behave["i"] = func(in int) map[string]int { return map[string]int{"true": in, "false": 0} }
	s.run("t", 3)
	// The whole false path is skipped in the same planning step that enqueues
	// yes (before yes executes); Merge still runs (RunAlways).
	s.expectTrace("t", "i", "~no", "~noTail", "yes", "m", "end")
	s.expectFinish(planner.ExecutionSucceeded)
}

func TestFailureStopsNewWorkButLetsRunningFinish(t *testing.T) {
	s := newSim(t, []string{"t:trigger", "a:set", "b:set", "a2:set", "b2:set"},
		"t.main>a.main", "t.main>b.main", "a.main>a2.main", "b.main>b2.main")
	s.fail["a"] = true
	s.run("t", 1)
	// b was already queued when a failed, so it still runs; nothing new starts.
	s.expectTrace("t", "a", "b")
	s.expectFinish(planner.ExecutionFailed)
}

func TestCancel(t *testing.T) {
	s := newSim(t, []string{"t:trigger", "a:set", "b:set"}, "t.main>a.main", "a.main>b.main")
	s.behave["a"] = func(in int) map[string]int {
		s.state.Cancelled = true // cancel arrives while a runs
		return map[string]int{"main": in}
	}
	s.run("t", 1)
	s.expectTrace("t", "a")
	s.expectFinish(planner.ExecutionCancelled)
}

func TestInactiveTriggerPathIsSkipped(t *testing.T) {
	s := newSim(t, []string{"manual:trigger", "other:trigger", "a:set", "b:set"},
		"manual.main>a.main", "other.main>b.main")
	s.run("manual", 1)
	s.expectTrace("manual", "~b", "a")
	s.expectFinish(planner.ExecutionSucceeded)
}

func TestLoop(t *testing.T) {
	s := newSim(t, []string{"t:trigger", "l:loop", "x:http", "y:set", "after:noop"},
		"t.main>l.main", "l.loop>x.main", "x.main>y.main", "y.main>l.continue", "l.done>after.main")
	var afterIn int
	s.behave["after"] = func(in int) map[string]int { afterIn = in; return map[string]int{"main": in} }
	s.run("t", 3)
	s.expectTrace("t",
		"l@l#1", "x@l#1", "y@l#1",
		"l@l#2", "x@l#2", "y@l#2",
		"l@l#3", "x@l#3", "y@l#3",
		"l@l#4", "after")
	s.expectFinish(planner.ExecutionSucceeded)
	if afterIn != 3 {
		t.Errorf("after received %d items from done, want 3", afterIn)
	}
}

func TestLoopWaitsForSideBranchInBody(t *testing.T) {
	// side is part of the body but does not lead back into continue. The next
	// iteration must still wait for it, whatever order workers pick runs in.
	s := newSim(t, []string{"t:trigger", "l:loop", "side:set", "x:set"},
		"t.main>l.main", "l.loop>side.main", "l.loop>x.main", "x.main>l.continue")
	s.lifo = true
	s.run("t", 2)
	s.expectTrace("t",
		"l@l#1", "x@l#1", "side@l#1",
		"l@l#2", "x@l#2", "side@l#2",
		"l@l#3")
	s.expectFinish(planner.ExecutionSucceeded)
}

func TestLoopWithoutItems(t *testing.T) {
	s := newSim(t, []string{"t:trigger", "l:loop", "x:set", "after:noop"},
		"t.main>l.main", "l.loop>x.main", "x.main>l.continue", "l.done>after.main")
	s.run("t", 0)
	// The loop still runs (RunAlways) to emit an empty done; the body never starts.
	s.expectTrace("t", "l@l#1", "~after")
	s.expectFinish(planner.ExecutionSucceeded)
}

func TestNestedLoops(t *testing.T) {
	s := newSim(t, []string{"t:trigger", "outer:loop", "inner:loop", "work:set", "sum:set", "end:noop"},
		"t.main>outer.main",
		"outer.loop>inner.main",
		"inner.loop>work.main", "work.main>inner.continue",
		"inner.done>sum.main", "sum.main>outer.continue",
		"outer.done>end.main")
	s.run("t", 2)
	s.expectTrace("t",
		"outer@outer#1",
		"inner@outer#1/inner#1", "work@outer#1/inner#1", "inner@outer#1/inner#2", "sum@outer#1",
		"outer@outer#2",
		"inner@outer#2/inner#1", "work@outer#2/inner#1", "inner@outer#2/inner#2", "sum@outer#2",
		"outer@outer#3", "end")
	s.expectFinish(planner.ExecutionSucceeded)
}

func TestLoopBodyWaitsForOuterInput(t *testing.T) {
	// cfg feeds the body from outside; the body must wait for it.
	s := newSim(t, []string{"t:trigger", "l:loop", "slow:set", "cfg:set", "m:merge"},
		"t.main>slow.main", "slow.main>cfg.main", "t.main>l.main",
		"l.loop>m.input1", "cfg.main>m.input2", "m.main>l.continue")
	s.run("t", 1)
	// l and slow become ready together and are enqueued in definition order.
	s.expectTrace("t", "l@l#1", "slow", "cfg", "m@l#1", "l@l#2")
	s.expectFinish(planner.ExecutionSucceeded)
}

func TestActiveRunBlocksFinish(t *testing.T) {
	g, _ := graph.Compile(workflowtest.Def([]string{"t:trigger", "a:set"}, "t.main>a.main"), workflowtest.Types())
	actions := planner.Plan(g, planner.State{Runs: map[planner.RunKey]planner.Run{
		{NodeID: "t"}: {Status: planner.StatusSucceeded, Items: map[string]int{"main": 1}},
		{NodeID: "a"}: {Status: planner.StatusRunning},
	}})
	if len(actions) != 0 {
		t.Fatalf("expected no actions while a runs, got %v", actions)
	}
}

func TestStallIsReported(t *testing.T) {
	g, _ := graph.Compile(workflowtest.Def([]string{"t:trigger", "a:set", "b:set"}, "t.main>a.main", "a.main>b.main"),
		workflowtest.Types())
	// Inconsistent state: a was cancelled although the execution was not.
	// b can never run; the planner must fail the execution, not report success.
	actions := planner.Plan(g, planner.State{Runs: map[planner.RunKey]planner.Run{
		{NodeID: "t"}: {Status: planner.StatusSucceeded, Items: map[string]int{"main": 1}},
		{NodeID: "a"}: {Status: planner.StatusCancelled},
	}})
	f, ok := actions[0].(planner.Finish)
	if len(actions) != 1 || !ok || f.Status != planner.ExecutionFailed || !strings.Contains(f.Reason, "stalled") {
		t.Fatalf("expected stalled failure, got %+v", actions)
	}
}

func TestResumeAfterCrash(t *testing.T) {
	// Planning is stateless: given a state with a loop mid-iteration, it
	// continues exactly where the persisted runs left off.
	g, _ := graph.Compile(workflowtest.Def([]string{"t:trigger", "l:loop", "x:set"},
		"t.main>l.main", "l.loop>x.main", "x.main>l.continue"), workflowtest.Types())
	actions := planner.Plan(g, planner.State{Runs: map[planner.RunKey]planner.Run{
		{NodeID: "t"}:               {Status: planner.StatusSucceeded, Items: map[string]int{"main": 2}},
		{NodeID: "l", Scope: "l#1"}: {Status: planner.StatusSucceeded, Items: map[string]int{"loop": 1}},
		{NodeID: "x", Scope: "l#1"}: {Status: planner.StatusSucceeded, Items: map[string]int{"main": 1}},
	}})
	want := planner.Enqueue{Key: planner.RunKey{NodeID: "l", Scope: "l#2"}, Iteration: 2, Idempotent: true,
		Inputs: []planner.InputRef{{Port: "continue", From: planner.RunKey{NodeID: "x", Scope: "l#1"}, FromPort: "main", Items: 1}}}
	if len(actions) != 1 || !reflect.DeepEqual(actions[0], want) {
		t.Fatalf("got %+v\nwant %+v", actions, want)
	}
}

func TestIterScopeOrdering(t *testing.T) {
	if got := planner.IterScope("", "l", 2); got != "l#2" {
		t.Errorf("IterScope = %q", got)
	}
	if got := planner.IterScope("o#1", "i", 10); got != "o#1/i#10" {
		t.Errorf("IterScope = %q", got)
	}
}
