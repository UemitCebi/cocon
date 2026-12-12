// Package planner decides what happens next in an execution (ENGINE.md §5.4).
// Plan is a pure function of the compiled graph and the persisted run state:
// no IO, no clock, deterministic output. Workers call it inside the commit
// transaction (with the execution row locked) and apply the returned actions.
package planner

import (
	"slices"

	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/workflow"
)

// Status of a node run (ENGINE.md §2.2).
type Status string

const (
	StatusQueued      Status = "queued"
	StatusRunning     Status = "running"
	StatusWaiting     Status = "waiting" // suspended until a time or a resume (ADR 0023)
	StatusSucceeded   Status = "succeeded"
	StatusSkipped     Status = "skipped"
	StatusFailed      Status = "failed"
	StatusInterrupted Status = "interrupted"
	StatusCancelled   Status = "cancelled"
)

// Active reports whether the run has not finished yet.
func (s Status) Active() bool { return s == StatusQueued || s == StatusRunning || s == StatusWaiting }

// Done reports whether the run finished in a way that lets successors proceed.
func (s Status) Done() bool { return s == StatusSucceeded || s == StatusSkipped }

// Broken reports whether the run ended the execution's progress.
func (s Status) Broken() bool { return s == StatusFailed || s == StatusInterrupted }

// RunKey identifies a node run within an execution.
type RunKey struct {
	NodeID string
	Scope  string
}

// Run is the planner's view of a persisted node run: status and output item
// counts per port. Payloads are never needed for planning.
type Run struct {
	Status Status
	Items  map[string]int
	// LoopDone is set on a Loop node's final run, which emitted on "done"
	// instead of starting another iteration.
	LoopDone bool
}

// State is everything the planner needs about an execution.
type State struct {
	Runs      map[RunKey]Run
	Cancelled bool
}

// ExecutionStatus is the terminal status of an execution.
type ExecutionStatus string

const (
	ExecutionSucceeded ExecutionStatus = "succeeded"
	ExecutionFailed    ExecutionStatus = "failed"
	ExecutionCancelled ExecutionStatus = "cancelled"
)

// InputRef points one input port of a new run at a predecessor's output.
type InputRef struct {
	Port     string // input port of the new run
	From     RunKey // run whose output is consumed
	FromPort string // output port of that run
	Items    int    // number of items on that output
}

// Action is an instruction for the worker.
type Action interface{ isAction() }

// Enqueue creates a queued node run.
type Enqueue struct {
	Key    RunKey
	Inputs []InputRef // grouped by input port, in connection order
	// Iteration is the 1-based iteration a Loop node run handles (0 otherwise).
	// Iteration 1 receives the loop's main input; later ones the continue items.
	Iteration int
	// Idempotent is copied from the node type; the crash sweeper uses it.
	Idempotent bool
}

// Skip records a node run that does not execute because it has no input
// items (dead path). It emits zero items on every port.
type Skip struct {
	Key    RunKey
	Inputs []InputRef
}

// Finish ends the execution.
type Finish struct {
	Status ExecutionStatus
	// Reason is set when the planner detects an inconsistency (a bug, not a user error).
	Reason string
}

func (Enqueue) isAction() {}
func (Skip) isAction()    {}
func (Finish) isAction()  {}

// Plan returns the actions that follow from state: new runs to enqueue, runs
// to skip, or finishing the execution. Calling it again with the same state
// returns the same actions; once applied, it returns nothing new.
func Plan(g *graph.Graph, st State) []Action {
	p := &planner{g: g, runs: make(map[RunKey]Run, len(st.Runs))}
	for k, r := range st.Runs {
		p.runs[k] = r
	}

	halted := st.Cancelled || p.anyBroken()
	if !halted {
		// Skips are applied to the working state immediately, so dead paths
		// propagate within one call; repeat until nothing changes.
		for changed := true; changed; {
			changed = p.pass()
		}
	}
	if p.anyActive() {
		return p.actions
	}

	switch {
	case st.Cancelled:
		p.actions = append(p.actions, Finish{Status: ExecutionCancelled})
	case halted:
		p.actions = append(p.actions, Finish{Status: ExecutionFailed})
	default:
		if missing := p.incomplete(); missing != "" {
			p.actions = append(p.actions, Finish{Status: ExecutionFailed, Reason: "planner: execution stalled, node " + missing + " can never run"})
		} else {
			p.actions = append(p.actions, Finish{Status: ExecutionSucceeded})
		}
	}
	return p.actions
}

type planner struct {
	g       *graph.Graph
	runs    map[RunKey]Run
	actions []Action
}

func (p *planner) anyBroken() bool {
	for _, r := range p.runs {
		if r.Status.Broken() {
			return true
		}
	}
	return false
}

func (p *planner) anyActive() bool {
	for _, r := range p.runs {
		if r.Status.Active() {
			return true
		}
	}
	return false
}

// pass evaluates every node in every active scope once.
func (p *planner) pass() bool {
	changed := false
	for _, scope := range p.activeScopes() {
		owner := p.scopeLoop(scope)
		for _, n := range p.g.Nodes {
			if n.Loop != owner || n.Kind == workflow.KindTrigger {
				continue
			}
			if n.Kind == workflow.KindLoop {
				changed = p.planLoop(n, scope) || changed
			} else {
				changed = p.planNode(n, scope) || changed
			}
		}
	}
	return changed
}

func (p *planner) planNode(n *graph.Node, scope string) bool {
	key := RunKey{n.ID, scope}
	if _, exists := p.runs[key]; exists {
		return false
	}
	inputs, total, ok := p.resolveInputs(n, scope, false)
	if !ok {
		return false
	}
	if total == 0 && !n.RunAlways {
		p.runs[key] = Run{Status: StatusSkipped}
		p.actions = append(p.actions, Skip{Key: key, Inputs: inputs})
	} else {
		p.runs[key] = Run{Status: StatusQueued}
		p.actions = append(p.actions, Enqueue{Key: key, Inputs: inputs, Idempotent: n.Idempotent})
	}
	return true
}

// planLoop drives a Loop node in scope: the first run consumes the main
// input; each later run starts after the previous iteration's body completed
// and consumes the continue items (ENGINE.md §4.5).
func (p *planner) planLoop(l *graph.Node, scope string) bool {
	k, last, ok := p.lastLoopRun(l, scope)
	if !ok {
		inputs, _, ready := p.resolveInputs(l, scope, false)
		if !ready {
			return false
		}
		key := RunKey{l.ID, IterScope(scope, l.ID, 1)}
		p.runs[key] = Run{Status: StatusQueued}
		p.actions = append(p.actions, Enqueue{Key: key, Inputs: inputs, Iteration: 1, Idempotent: l.Idempotent})
		return true
	}
	if last.Status != StatusSucceeded || last.LoopDone {
		return false
	}
	iter := IterScope(scope, l.ID, k)
	if !p.bodyComplete(l, iter) {
		return false
	}
	inputs, _, ready := p.resolveInputs(l, iter, true)
	if !ready {
		return false
	}
	key := RunKey{l.ID, IterScope(scope, l.ID, k+1)}
	p.runs[key] = Run{Status: StatusQueued}
	p.actions = append(p.actions, Enqueue{Key: key, Inputs: inputs, Iteration: k + 1, Idempotent: l.Idempotent})
	return true
}

// lastLoopRun returns the highest iteration run of loop l in scope.
func (p *planner) lastLoopRun(l *graph.Node, scope string) (int, Run, bool) {
	var last Run
	k := 0
	for {
		r, ok := p.runs[RunKey{l.ID, IterScope(scope, l.ID, k+1)}]
		if !ok {
			return k, last, k > 0
		}
		k, last = k+1, r
	}
}

// bodyComplete reports whether every node directly in the iteration scope
// (innermost loop l) has finished.
func (p *planner) bodyComplete(l *graph.Node, iter string) bool {
	for _, n := range l.Body {
		if n.Loop == l && !p.completed(n, iter) {
			return false
		}
	}
	return true
}

func (p *planner) completed(n *graph.Node, scope string) bool {
	if n.Kind == workflow.KindLoop {
		_, last, ok := p.lastLoopRun(n, scope)
		return ok && last.LoopDone && last.Status.Done()
	}
	r, ok := p.runs[RunKey{n.ID, scope}]
	return ok && r.Status.Done()
}

// resolveInputs resolves all input edges of n for a run in scope. back selects
// the continue edges of a Loop node (scope is then the finished iteration);
// otherwise back-edges are ignored. ok is false while any source is unfinished.
func (p *planner) resolveInputs(n *graph.Node, scope string, back bool) ([]InputRef, int, bool) {
	var refs []InputRef
	total := 0
	for _, port := range sortedPorts(n.In) {
		for _, e := range n.In[port] {
			if e.Back != back {
				continue
			}
			from, items, ok := p.source(e, scope)
			if !ok {
				return nil, 0, false
			}
			refs = append(refs, InputRef{Port: port, From: from, FromPort: e.FromPort, Items: items})
			total += items
		}
	}
	return refs, total, true
}

// source finds the finished run that feeds edge e for a consumer in scope.
func (p *planner) source(e *graph.Edge, scope string) (RunKey, int, bool) {
	src := e.From
	home := prefix(scope, src.Depth)

	if src.Kind == workflow.KindLoop {
		switch e.FromPort {
		case workflow.PortLoop:
			// The consumer is in the loop body; its scope names the iteration.
			key := RunKey{src.ID, prefix(scope, src.Depth+1)}
			r, ok := p.runs[key]
			if !ok || !r.Status.Done() {
				return RunKey{}, 0, false
			}
			return key, r.Items[e.FromPort], true
		case workflow.PortDone:
			k, last, ok := p.lastLoopRun(src, home)
			if !ok || !last.LoopDone || !last.Status.Done() {
				return RunKey{}, 0, false
			}
			return RunKey{src.ID, IterScope(home, src.ID, k)}, last.Items[e.FromPort], true
		}
	}

	key := RunKey{src.ID, home}
	r, ok := p.runs[key]
	if !ok {
		// A trigger that did not start this execution never runs: it counts
		// as finished with no items, so its downstream path is skipped.
		if src.Kind == workflow.KindTrigger {
			return key, 0, true
		}
		return RunKey{}, 0, false
	}
	if !r.Status.Done() {
		return RunKey{}, 0, false
	}
	return key, r.Items[e.FromPort], true
}

// activeScopes lists the top scope plus every iteration scope whose loop run
// succeeded and started an iteration, in deterministic order.
func (p *planner) activeScopes() []string {
	scopes := []string{""}
	for i := 0; i < len(scopes); i++ {
		parent := scopes[i]
		owner := p.scopeLoop(parent)
		for _, l := range p.g.Nodes {
			if l.Kind != workflow.KindLoop || l.Loop != owner {
				continue
			}
			for k := 1; ; k++ {
				iter := IterScope(parent, l.ID, k)
				r, ok := p.runs[RunKey{l.ID, iter}]
				if !ok {
					break
				}
				if r.Status == StatusSucceeded && !r.LoopDone {
					scopes = append(scopes, iter)
				}
			}
		}
	}
	slices.SortStableFunc(scopes, compareScopes)
	return scopes
}

// scopeLoop returns the innermost loop of a scope (nil for the top level).
func (p *planner) scopeLoop(scope string) *graph.Node {
	segs := segments(scope)
	if len(segs) == 0 {
		return nil
	}
	id, _, err := parseSegment(segs[len(segs)-1])
	if err != nil {
		return nil
	}
	n, _ := p.g.Node(id)
	return n
}

// incomplete returns the ID of a top-level node that has no finished run
// although nothing is active — a planner or state inconsistency.
func (p *planner) incomplete() string {
	for _, n := range p.g.Nodes {
		if n.Loop != nil || n.Kind == workflow.KindTrigger {
			continue
		}
		if !p.completed(n, "") {
			return n.ID
		}
	}
	return ""
}

func sortedPorts(m map[string][]*graph.Edge) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
