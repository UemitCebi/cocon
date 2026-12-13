package testrun

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
)

// sideEffectTypes are node types outside category "action" that reach
// beyond the test run: sub-workflows start real executions, approvals wait
// for a person.
var sideEffectTypes = []string{"core.executeWorkflow", "core.approval"}

// HasSideEffects reports whether a node type must be pinned or live in a
// test (ADR 0028).
func HasSideEffects(d sdk.Description) bool {
	return d.Category == "action" || slices.Contains(sideEffectTypes, d.Type)
}

// Prepared is the test copy of a workflow for one fixture.
type Prepared struct {
	Def *workflow.Definition
	// UsesCredentials: a node of the copy still has credentials, so the
	// caller needs permission to use them.
	UsesCredentials bool
}

// Prepare builds the test copy of a resolved workflow: pinned nodes become
// test.pinned@1, nodes with side effects must be pinned or live, and error
// workflows and data saving settings are switched to what tests need. The
// original definition is not changed.
func Prepare(def *workflow.Definition, f *Fixture, reg *registry.Registry) (*Prepared, error) {
	cp, err := clone(def)
	if err != nil {
		return nil, err
	}
	byID := map[string]int{}
	for i, n := range cp.Nodes {
		byID[n.ID] = i
	}
	for id := range f.Pin {
		if _, ok := byID[id]; !ok {
			return nil, fmt.Errorf("pin: unknown node %q", id)
		}
	}
	for _, id := range f.Live {
		if _, ok := byID[id]; !ok {
			return nil, fmt.Errorf("live: unknown node %q", id)
		}
		if _, ok := f.Pin[id]; ok {
			return nil, fmt.Errorf("node %q is both pinned and live", id)
		}
	}
	for id := range f.Expect.Nodes {
		if _, ok := byID[id]; !ok {
			return nil, fmt.Errorf("expect: unknown node %q", id)
		}
	}
	if f.Trigger != "" {
		if _, ok := byID[f.Trigger]; !ok {
			return nil, fmt.Errorf("trigger: unknown node %q", f.Trigger)
		}
	}

	p := &Prepared{Def: cp}
	var unsafe []string
	for i := range cp.Nodes {
		n := &cp.Nodes[i]
		if n.Type == PinnedType {
			return nil, fmt.Errorf("node %q: %s is only used by test runs", n.ID, PinnedType)
		}
		ref, err := workflow.ParseTypeRef(n.Type)
		if err != nil {
			return nil, fmt.Errorf("node %q: %w", n.ID, err)
		}
		impl, ok := reg.Node(ref)
		if !ok {
			return nil, fmt.Errorf("node %q: unknown node type %s", n.ID, n.Type)
		}
		info, _ := reg.Lookup(ref)
		d := impl.Describe()
		pins, pinned := f.Pin[n.ID]
		switch {
		case pinned:
			if err := pin(n, pins, d, info); err != nil {
				return nil, err
			}
		case HasSideEffects(d) && !slices.Contains(f.Live, n.ID):
			unsafe = append(unsafe, n.ID)
		}
		if len(n.Credentials) > 0 {
			p.UsesCredentials = true
		}
	}
	if len(unsafe) > 0 {
		return nil, fmt.Errorf("nodes with side effects must be pinned or listed in live: %s", strings.Join(unsafe, ", "))
	}
	// Every pinned node now has the single input "main".
	for i, c := range cp.Connections {
		if _, ok := f.Pin[c.To]; ok {
			cp.Connections[i].ToPort = workflow.PortMain
		}
	}
	cp.Connections = dedupe(cp.Connections)
	cp.Settings.ErrorWorkflow = ""
	cp.Settings.SaveData = "all"
	return p, nil
}

// pin replaces node n by test.pinned@1 emitting items.
func pin(n *workflow.Node, items map[string][]map[string]any, d sdk.Description, info workflow.TypeInfo) error {
	if info.Kind != workflow.KindAction {
		return fmt.Errorf("pin: node %q is a %s and cannot be pinned", n.ID, kindName(info.Kind))
	}
	ports := info.Outputs
	if info.OutputsFor != nil {
		var err error
		if ports, err = info.OutputsFor(n.Params); err != nil {
			return fmt.Errorf("pin: node %q: %w", n.ID, err)
		}
	}
	for port := range items {
		if !hasPort(ports, port) {
			return fmt.Errorf("pin: node %q has no output port %q (ports: %s)", n.ID, port, strings.Join(ports, ", "))
		}
	}
	data, err := encodePinned(items)
	if err != nil {
		return fmt.Errorf("pin: node %q: %w", n.ID, err)
	}
	anyPorts := make([]any, len(ports))
	for i, p := range ports {
		anyPorts[i] = p
	}
	n.Type = PinnedType
	n.Params = map[string]any{"ports": anyPorts, "data": data}
	n.Credentials = nil
	// The error output stays declared so that its connections remain
	// valid; a pinned node never fails, so nothing is emitted there.
	onError := ""
	if n.Settings.OnError == "errorOutput" {
		onError = "errorOutput"
	}
	n.Settings = workflow.NodeSettings{OnError: onError, AlwaysRun: n.Settings.AlwaysRun || d.RunAlways}
	return nil
}

func kindName(k workflow.Kind) string {
	switch k {
	case workflow.KindTrigger:
		return "trigger"
	case workflow.KindLoop:
		return "loop"
	}
	return "node"
}

func dedupe(cs []workflow.Connection) []workflow.Connection {
	seen := map[workflow.Connection]bool{}
	out := cs[:0]
	for _, c := range cs {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

func clone(def *workflow.Definition) (*workflow.Definition, error) {
	b, err := json.Marshal(def)
	if err != nil {
		return nil, err
	}
	return workflow.Parse(b)
}
