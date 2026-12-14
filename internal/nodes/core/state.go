package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"cocon.xebi.io/internal/wfstate"
	"cocon.xebi.io/pkg/sdk"
)

// SetState stages changes to the workflow state (ADR 0032), saved when the
// execution succeeds. Its items pass through unchanged.
type SetState struct{}

func (SetState) Describe() sdk.Description {
	return sdk.Description{Type: "core.setState", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Set Workflow State", Category: "transform",
		Description: "Stages changes to the workflow state (read as state.<key> in later executions); saved only when the execution succeeds. " +
			"set: value of the last item; max/min: greatest/smallest value over all items and the current state (numbers, RFC 3339 times, text). " +
			"null removes a key. Items pass through.",
		Inputs: main, Outputs: main, Idempotent: true,
		Params: schema(`{"type":"object","properties":{
			"set":{"type":"object","description":"key -> value; the last item's value wins; null removes the key"},
			"max":{"type":"object","description":"key -> value; keeps the greatest of all items and the current state (watermarks)"},
			"min":{"type":"object","description":"key -> value; keeps the smallest of all items and the current state"}}}`)}
}

func (SetState) Execute(_ context.Context, in sdk.Input, out sdk.Output) error {
	r, ok := in.(wfstate.Reader)
	w, ok2 := out.(wfstate.Writer)
	if !ok || !ok2 {
		return sdk.Permanent(errors.New("workflow state is not available in this run"))
	}
	snap := r.WorkflowState()
	if snap == nil {
		snap = map[string]any{}
	}
	writes := map[string]any{}
	// best holds the max/min candidates, starting from the snapshot.
	best := map[string]any{}
	op := map[string]string{}
	for i, it := range in.Items("main") {
		params := map[string]map[string]any{}
		for _, name := range []string{"set", "max", "min"} {
			var m map[string]any
			if err := in.ParamInto(name, i, &m); err != nil {
				return sdk.Permanent(err)
			}
			params[name] = m
		}
		for _, name := range []string{"set", "max", "min"} {
			for _, k := range slices.Sorted(maps.Keys(params[name])) {
				if err := wfstate.CheckKey(k); err != nil {
					return sdk.Permanent(err)
				}
				if prev, ok := op[k]; ok && prev != name {
					return sdk.Permanent(fmt.Errorf("state key %q is used in both %s and %s", k, prev, name))
				}
				op[k] = name
				v := params[name][k]
				if name == "set" {
					writes[k] = v
					continue
				}
				if v == nil {
					continue
				}
				cur, ok := best[k]
				if !ok {
					cur = snap[k]
				}
				if cur == nil {
					best[k] = v
					continue
				}
				c, err := wfstate.Compare(v, cur)
				if err != nil {
					return sdk.Permanent(fmt.Errorf("state key %q: %w", k, err))
				}
				if (name == "max" && c > 0) || (name == "min" && c < 0) {
					best[k] = v
				} else {
					best[k] = cur
				}
			}
		}
		out.Emit("main", sdk.Item{JSON: it.JSON, Binary: it.Binary, Lineage: []sdk.ItemRef{{Port: "main", Index: i}}})
	}
	for k, v := range best {
		if old, ok := snap[k]; ok && old != nil {
			if c, err := wfstate.Compare(v, old); err == nil && c == 0 {
				continue // unchanged
			}
		}
		writes[k] = v
	}
	if len(writes) == 0 {
		return nil
	}
	after := maps.Clone(snap)
	wfstate.Apply(after, writes)
	if _, err := wfstate.Check(after); err != nil {
		return sdk.Permanent(err)
	}
	w.SetWorkflowState(writes)
	return nil
}
