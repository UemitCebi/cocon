package testrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/workflow"
)

// ErrNotRecordable reports an execution that cannot become a fixture.
var ErrNotRecordable = errors.New("testrun: execution cannot be recorded")

// RecordedRun is one node run of a recorded execution, in run order.
type RecordedRun struct {
	NodeID  string
	Status  string
	Error   string
	Outputs map[string][]map[string]any
	// Binary: some output item carried binary data, which fixtures leave out.
	Binary bool
}

// Recording is a fixture made from an execution, with what the caller
// should review.
type Recording struct {
	Fixture  *Fixture `json:"fixture"`
	Warnings []string `json:"warnings"`
}

// Record turns a finished execution into a fixture (ADR 0028): the trigger's
// items become the input, nodes with side effects are pinned with what
// they emitted, and every other node is expected to do what it did.
func Record(ctx context.Context, st *store.Store, reg *registry.Registry, tenantID uuid.UUID, ex sqlcgen.Execution) (*Recording, error) {
	if ex.Mode == Mode {
		return nil, fmt.Errorf("%w: it is a test run; record a real execution", ErrNotRecordable)
	}
	def, err := st.LoadDefinition(ctx, tenantID, ex.WorkflowID, ex.VersionID)
	if err != nil {
		return nil, err
	}
	runs, err := LoadRuns(ctx, st, tenantID, ex)
	if err != nil {
		return nil, err
	}
	rec, err := RecordRuns(def, reg, ex.Status, runs)
	if err != nil {
		return nil, err
	}
	rec.Fixture.Description = "recorded from execution " + ex.ID.String()
	return rec, nil
}

// LoadRuns loads the node runs of a finished execution with their outputs.
func LoadRuns(ctx context.Context, st *store.Store, tenantID uuid.UUID, ex sqlcgen.Execution) ([]RecordedRun, error) {
	switch {
	case ex.Status != "succeeded" && ex.Status != "failed":
		return nil, fmt.Errorf("%w: it is %s; only succeeded and failed executions can be recorded", ErrNotRecordable, ex.Status)
	case ex.DataPrunedAt.Valid:
		return nil, fmt.Errorf("%w: its data was removed by retention", ErrNotRecordable)
	}
	summaries, err := st.NodeRuns(ctx, tenantID, ex.ID)
	if err != nil {
		return nil, err
	}
	runs := make([]RecordedRun, 0, len(summaries))
	for _, s := range summaries {
		run := RecordedRun{NodeID: s.NodeID, Status: s.Status, Error: errorMessage(s.Error), Outputs: map[string][]map[string]any{}}
		for _, port := range slices.Sorted(maps.Keys(s.ItemCounts)) {
			raw, err := st.LoadOutputItems(ctx, tenantID, ex.ID, store.InputRef{FromNode: s.NodeID, FromScope: s.Scope, FromPort: port})
			if err != nil {
				return nil, err
			}
			items, binary, err := decodeItems(raw)
			if err != nil {
				return nil, fmt.Errorf("output of %s.%s: %w", s.NodeID, port, err)
			}
			if len(items) != s.ItemCounts[port] {
				return nil, fmt.Errorf("%w: the outputs of %s were not saved (settings.saveData)", ErrNotRecordable, s.NodeID)
			}
			run.Outputs[port] = items
			run.Binary = run.Binary || binary
		}
		runs = append(runs, run)
	}
	return runs, nil
}

// RecordRuns builds the fixture from a workflow version and its runs.
func RecordRuns(def *workflow.Definition, reg *registry.Registry, status string, runs []RecordedRun) (*Recording, error) {
	byNode := map[string][]RecordedRun{}
	for _, r := range runs {
		byNode[r.NodeID] = append(byNode[r.NodeID], r)
	}
	f := &Fixture{Pin: map[string]map[string][]map[string]any{}, Expect: Expect{Status: status, Nodes: map[string]NodeExpect{}}}
	rec := &Recording{Fixture: f, Warnings: []string{}}
	warn := func(format string, args ...any) { rec.Warnings = append(rec.Warnings, fmt.Sprintf(format, args...)) }
	for _, n := range def.Nodes {
		ref, err := workflow.ParseTypeRef(n.Type)
		if err != nil {
			return nil, err
		}
		impl, ok := reg.Node(ref)
		if !ok {
			return nil, fmt.Errorf("%w: node %s has type %s, which this server does not know", ErrNotRecordable, n.ID, n.Type)
		}
		info, _ := reg.Lookup(ref)
		nodeRuns := byNode[n.ID]
		ran := slices.ContainsFunc(nodeRuns, func(r RecordedRun) bool { return r.Status != "skipped" })
		if slices.ContainsFunc(nodeRuns, func(r RecordedRun) bool { return r.Binary }) {
			warn("%s emitted binary data, which fixtures leave out", n.ID)
		}
		switch {
		case info.Kind == workflow.KindTrigger:
			if !ran {
				continue
			}
			if f.Trigger != "" {
				return nil, fmt.Errorf("%w: more than one trigger ran", ErrNotRecordable)
			}
			f.Trigger = n.ID
			input, err := json.Marshal(concat(nodeRuns)[workflow.PortMain])
			if err != nil {
				return nil, err
			}
			f.Input = input
		case HasSideEffects(impl.Describe()):
			pins := map[string][]map[string]any{}
			if ran {
				first := nodeRuns[slices.IndexFunc(nodeRuns, func(r RecordedRun) bool { return r.Status != "skipped" })]
				for port, items := range first.Outputs {
					if port != workflow.PortError && len(items) > 0 {
						pins[port] = items
					}
				}
				if len(nodeRuns) > 1 {
					warn("%s ran %d times; it is pinned with the items of its first run, which it emits on every run", n.ID, len(nodeRuns))
				}
				if first.Error != "" {
					warn("%s failed in this run (%s); a pinned node never fails, so edit the fixture to test the failure path", n.ID, first.Error)
				}
			}
			f.Pin[n.ID] = pins
			f.Expect.Nodes[n.ID] = NodeExpect{Ran: &ran}
		default:
			ne := NodeExpect{}
			if !ran {
				ne.Ran = &ran
				f.Expect.Nodes[n.ID] = ne
				continue
			}
			for _, r := range nodeRuns {
				if r.Error != "" && ne.Error == "" {
					ne.Error = r.Error
				}
			}
			outputs := concat(nodeRuns)
			if len(outputs) == 0 {
				ne.Ran = &ran
			}
			for port, items := range outputs {
				if ne.Ports == nil {
					ne.Ports = map[string]PortExpect{}
				}
				if len(items) == 0 {
					zero := 0
					ne.Ports[port] = PortExpect{Count: &zero}
				} else {
					ne.Ports[port] = PortExpect{Items: items}
				}
			}
			f.Expect.Nodes[n.ID] = ne
		}
	}
	if f.Trigger == "" {
		return nil, fmt.Errorf("%w: no trigger ran", ErrNotRecordable)
	}
	if len(f.Pin) == 0 {
		f.Pin = nil
	}
	return rec, nil
}

// concat joins a node's outputs per port over its runs in run order.
func concat(runs []RecordedRun) map[string][]map[string]any {
	out := map[string][]map[string]any{}
	for _, r := range runs {
		for port, items := range r.Outputs {
			out[port] = append(out[port], items...)
		}
	}
	return out
}

// decodeItems returns the JSON of stored items with exact numbers and
// whether any carried binary data.
func decodeItems(raw []byte) ([]map[string]any, bool, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var items []struct {
		JSON   map[string]any  `json:"json"`
		Binary json.RawMessage `json:"binary"`
	}
	if err := dec.Decode(&items); err != nil {
		return nil, false, err
	}
	out := make([]map[string]any, len(items))
	binary := false
	for i, it := range items {
		out[i] = it.JSON
		if out[i] == nil {
			out[i] = map[string]any{}
		}
		binary = binary || (len(it.Binary) > 0 && string(it.Binary) != "null" && string(it.Binary) != "{}")
	}
	return out, binary, nil
}
