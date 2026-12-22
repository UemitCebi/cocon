// Package crystallize turns the succeeded traces of an agent task into a
// workflow draft (ADR 0045 step 2). It compares what the calls of repeated
// attempts have in common: values that never change become literals, values
// that came out of an earlier step become references to it, and the rest
// becomes the workflow's input. The result is a linear draft, one fixture
// per trace and a report of what could not be explained. The package is
// pure; loading traces and validating the draft is the caller's job.
package crystallize

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/deploy"
	"cocon.xebi.io/internal/testrun"
	"cocon.xebi.io/internal/workflow"
)

// Bounds of a proposal.
const (
	// MinTraces is the least number of alike traces a draft is built from.
	MinTraces = 3
	// DefaultTraces is how many of the latest traces are looked at.
	DefaultTraces = 10
	// MaxTraces bounds the traces a caller may name.
	MaxTraces = 20
	// MaxCalls bounds the calls of one trace.
	MaxCalls = 50
	// maxFixtureBytes bounds the fixtures of one answer; the newest that
	// fit are kept.
	maxFixtureBytes = 1 << 20
)

// StartID is the ID of a draft's trigger node.
const StartID = "start"

// Call is one call_node of a trace.
type Call struct {
	ExecutionID uuid.UUID
	Status      string // the execution's status
	Error       string
	Type        string
	Params      map[string]any
	Credentials map[string]string // slot → credential name
	Input       []map[string]any
	Outputs     map[string][]map[string]any // port → items
	// Binary: an output item carried binary data, which is left out here.
	Binary bool
	// SideEffects: tests pin the node (testrun.HasSideEffects).
	SideEffects bool
}

// Trace is one succeeded attempt at the task.
type Trace struct {
	ID    uuid.UUID
	Calls []Call
	// Problem says why the trace cannot be used (e.g. its data was
	// removed); empty: it can.
	Problem string
}

// Fixture is a fixture as run_tests takes it.
type Fixture struct {
	Key     string           `json:"key"`
	Name    string           `json:"name"`
	Trace   uuid.UUID        `json:"trace"`
	Fixture *testrun.Fixture `json:"fixture"`
}

// Proposal is a workflow draft made from traces. Nothing is saved.
type Proposal struct {
	Task string `json:"task"`
	Key  string `json:"key"`
	// Definition is nil when fewer than MinTraces traces are alike.
	Definition *workflow.Definition `json:"definition"`
	Fixtures   []Fixture            `json:"fixtures"`
	Report     Report               `json:"report"`
	// Issues are the validation findings of the draft.
	Issues workflow.Issues `json:"issues"`
}

// Report explains a proposal.
type Report struct {
	// Used are the traces the draft is built from.
	Used []uuid.UUID `json:"used"`
	// Params say how each parameter of each step was explained.
	Params []Param `json:"params"`
	// Inputs are the fields of the workflow's input.
	Inputs []string `json:"inputs"`
	// Unexplained is what the agent should look at first.
	Unexplained []Unexplained `json:"unexplained"`
	// NotCovered are succeeded traces the draft does not cover.
	NotCovered []NotCovered `json:"notCovered"`
	// IgnoredCalls are calls that failed inside a succeeded trace.
	IgnoredCalls []IgnoredCall `json:"ignoredCalls"`
	Warnings     []string      `json:"warnings"`
}

// Kinds of a Param.
const (
	KindLiteral   = "literal"
	KindInput     = "input"
	KindReference = "reference"
)

// Param is one explained value of a node.
type Param struct {
	NodeID string `json:"nodeId"`
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	// Expression is set for inputs and references.
	Expression string `json:"expression,omitempty"`
}

// Unexplained is a value the draft may get wrong.
type Unexplained struct {
	NodeID string `json:"nodeId"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// NotCovered are traces of one other shape, or unusable ones.
type NotCovered struct {
	Shape  []string    `json:"shape,omitempty"`
	Traces []uuid.UUID `json:"traces"`
	Reason string      `json:"reason"`
}

// IgnoredCall is a failed call the draft leaves out.
type IgnoredCall struct {
	TraceID     uuid.UUID `json:"traceId"`
	ExecutionID uuid.UUID `json:"executionId"`
	Type        string    `json:"type"`
	Error       string    `json:"error,omitempty"`
}

// SuggestKey derives a workflow key from a task name.
func SuggestKey(task string) string {
	var segs []string
	for s := range strings.SplitSeq(task, "/") {
		if strings.Trim(s, "-_.") != "" {
			segs = append(segs, deploy.SuggestKey(s))
		}
	}
	if k := strings.Join(segs, "/"); deploy.ValidKey(k) {
		return k
	}
	return deploy.SuggestKey(task)
}

// FixtureName is the name of the fixture made from a trace. The end of the
// ID is used: UUIDv7s of one session share their start.
func FixtureName(trace uuid.UUID) string {
	s := trace.String()
	return "trace-" + s[len(s)-12:]
}

// group are traces of one shape.
type group struct {
	shape  []string
	traces []Trace
}

// Propose builds a draft from succeeded traces, newest first.
func Propose(task, key string, traces []Trace) (*Proposal, error) {
	p := &Proposal{Task: task, Key: key, Fixtures: []Fixture{}, Issues: workflow.Issues{}, Report: Report{Used: []uuid.UUID{},
		Params: []Param{}, Inputs: []string{}, Unexplained: []Unexplained{}, NotCovered: []NotCovered{}, IgnoredCalls: []IgnoredCall{}, Warnings: []string{}}}
	groups := p.group(traces)
	if len(groups) == 0 || len(groups[0].traces) < MinTraces {
		for _, g := range groups {
			p.Report.NotCovered = append(p.Report.NotCovered, NotCovered{Shape: g.shape, Traces: ids(g.traces),
				Reason: fmt.Sprintf("a draft needs %d succeeded traces with the same steps; this shape has %d", MinTraces, len(g.traces))})
		}
		p.warn("no draft: %d succeeded traces with the same steps are needed; repeat the task with call_node and close each attempt with end_trace", MinTraces)
		return p, nil
	}
	main := groups[0]
	for _, g := range groups[1:] {
		p.Report.NotCovered = append(p.Report.NotCovered, NotCovered{Shape: g.shape, Traces: ids(g.traces), Reason: difference(main.shape, g.shape)})
	}
	for _, r := range runs(main.shape) {
		if r.n > 1 {
			p.warn("steps %d to %d repeat the same call; if their number depends on the data, replace them with one node that gets one item per element (Split Out) or with a Loop",
				r.at+1, r.at+r.n)
		}
	}
	p.Report.Used = ids(main.traces)
	b := &builder{p: p, traces: main.traces, inputs: make([]map[string]any, len(main.traces))}
	b.build()
	from := &workflow.CrystallizedFrom{Task: task}
	for _, id := range p.Report.Used {
		from.Traces = append(from.Traces, id.String())
	}
	p.Definition.CrystallizedFrom = from
	p.Report.Inputs = slices.Sorted(maps.Keys(b.inputNames()))
	return p, b.fixtures()
}

func (p *Proposal) warn(format string, args ...any) {
	p.Report.Warnings = append(p.Report.Warnings, fmt.Sprintf(format, args...))
}

// group drops failed calls and groups usable traces by shape, the largest
// group first and among equals the one with the newest trace.
func (p *Proposal) group(traces []Trace) []group {
	var groups []group
	at := map[string]int{}
	for _, t := range traces {
		reason := t.Problem
		var calls []Call
		for _, c := range t.Calls {
			if c.Status == "succeeded" {
				calls = append(calls, c)
				continue
			}
			p.Report.IgnoredCalls = append(p.Report.IgnoredCalls, IgnoredCall{TraceID: t.ID, ExecutionID: c.ExecutionID, Type: c.Type, Error: c.Error})
		}
		if reason == "" && len(calls) == 0 {
			reason = "no call of the trace succeeded"
		}
		if reason != "" {
			p.Report.NotCovered = append(p.Report.NotCovered, NotCovered{Traces: []uuid.UUID{t.ID}, Reason: reason})
			continue
		}
		t.Calls = calls
		shape := make([]string, len(calls))
		for i, c := range calls {
			shape[i] = c.shape()
		}
		k := strings.Join(shape, "\n")
		i, ok := at[k]
		if !ok {
			i = len(groups)
			at[k] = i
			groups = append(groups, group{shape: shape})
		}
		groups[i].traces = append(groups[i].traces, t)
	}
	slices.SortStableFunc(groups, func(a, b group) int { return len(b.traces) - len(a.traces) })
	return groups
}

// shape is what must agree between traces for a step to be the same step:
// node type, credential names, parameter names, and where the node chooses
// an output (If, Switch) the ports it chose.
func (c Call) shape() string {
	var parts []string
	for _, slot := range slices.Sorted(maps.Keys(c.Credentials)) {
		parts = append(parts, slot+"="+c.Credentials[slot])
	}
	parts = append(parts, slices.Sorted(maps.Keys(c.Params))...)
	s := c.Type + "(" + strings.Join(parts, ", ") + ")"
	var ports []string
	for _, port := range slices.Sorted(maps.Keys(c.Outputs)) {
		if port != workflow.PortMain && len(c.Outputs[port]) > 0 {
			ports = append(ports, port)
		}
	}
	if len(ports) > 0 {
		s += " → " + strings.Join(ports, ", ")
	}
	return s
}

// run is n equal consecutive steps from index at.
type run struct {
	step  string
	at, n int
}

func runs(shape []string) []run {
	var out []run
	for i, s := range shape {
		if len(out) > 0 && out[len(out)-1].step == s {
			out[len(out)-1].n++
			continue
		}
		out = append(out, run{step: s, at: i, n: 1})
	}
	return out
}

// difference says why a shape is not the main one.
func difference(main, other []string) string {
	a, b := runs(main), runs(other)
	if slices.EqualFunc(a, b, func(x, y run) bool { return x.step == y.step }) {
		for i := range a {
			if a[i].n != b[i].n {
				return fmt.Sprintf("%s runs %d times in a row here and %d times in the draft: this looks like a loop over items; proposals are linear, so build that step with one item per element (Split Out) or a Loop",
					nodeType(a[i].step), b[i].n, a[i].n)
			}
		}
	}
	types := func(shape []string) []string {
		out := make([]string, len(shape))
		for i, s := range shape {
			out[i] = nodeType(s)
		}
		return out
	}
	if slices.Equal(types(main), types(other)) {
		return "the same node types with other parameters, credentials or output ports"
	}
	return "other steps than the draft (a branch or another way to do the task); proposals are linear, so add an If or Switch if both are needed"
}

func nodeType(step string) string { t, _, _ := strings.Cut(step, "("); return t }

func ids(ts []Trace) []uuid.UUID {
	out := make([]uuid.UUID, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	return out
}

// fixtures makes one fixture per trace: the trigger input, action nodes
// pinned with what they returned, every other node expected to do what it
// did, and the last step's output.
func (b *builder) fixtures() error {
	size, binary := 0, false
	for t, tr := range b.traces {
		input, err := json.Marshal(b.inputs[t])
		if err != nil {
			return err
		}
		f := &testrun.Fixture{Description: "from trace " + tr.ID.String(), Input: input, Pin: map[string]map[string][]map[string]any{},
			Expect: testrun.Expect{Status: "succeeded", Nodes: map[string]testrun.NodeExpect{}}}
		if b.inputs[t] == nil {
			f.Input = json.RawMessage(`{}`)
		}
		for _, n := range b.nodes {
			ran := true
			ne := testrun.NodeExpect{Ran: &ran}
			if n.call >= 0 && tr.Calls[n.call].SideEffects {
				c := tr.Calls[n.call]
				binary = binary || c.Binary
				pins := map[string][]map[string]any{}
				for port, items := range c.Outputs {
					if port != workflow.PortError && len(items) > 0 {
						pins[port] = items
					}
				}
				f.Pin[n.node.ID] = pins
			}
			if last := n.call == len(tr.Calls)-1; last || !n.pinned(tr) {
				if items := n.items[t]; len(items) > 0 {
					ne.Ports = map[string]testrun.PortExpect{n.port: {Items: items}}
				}
			}
			f.Expect.Nodes[n.node.ID] = ne
		}
		if len(f.Pin) == 0 {
			f.Pin = nil
		}
		raw, err := json.Marshal(f)
		if err != nil {
			return err
		}
		if size += len(raw); size > maxFixtureBytes && t > 0 {
			b.p.warn("the fixtures of %d older traces are left out: together they exceed %d KiB", len(b.traces)-t, maxFixtureBytes>>10)
			break
		}
		b.p.Fixtures = append(b.p.Fixtures, Fixture{Key: b.p.Key, Name: FixtureName(tr.ID), Trace: tr.ID, Fixture: f})
	}
	if binary {
		b.p.warn("some steps returned binary data, which the fixtures leave out")
	}
	b.p.warn("the fixtures hold real data of the traces; replace personal data and secrets before storing them")
	return nil
}
