package testrun

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
)

// Observed is what a test run did.
type Observed struct {
	Status string
	// Error is the execution's error message, if it failed.
	Error string
	Nodes map[string]*ObservedNode
	// State is the workflow state the run would save (its snapshot if it
	// changed nothing).
	State map[string]any
}

// ObservedNode collects all runs of a node (loops and sub-scopes run a node
// more than once).
type ObservedNode struct {
	// Ran: at least one run that was not skipped.
	Ran bool
	// Errors are the error messages of failed runs.
	Errors []string
	// Outputs are the items per port, concatenated across runs in run order.
	Outputs map[string][]map[string]any
}

// Failure is one assertion that did not hold.
type Failure struct {
	Node    string `json:"node,omitempty"`
	Port    string `json:"port,omitempty"`
	Message string `json:"message"`
}

func (f Failure) String() string {
	switch {
	case f.Port != "":
		return fmt.Sprintf("%s.%s: %s", f.Node, f.Port, f.Message)
	case f.Node != "":
		return fmt.Sprintf("%s: %s", f.Node, f.Message)
	}
	return f.Message
}

// Check evaluates a fixture's expectations; no failures means it passed.
func Check(e Expect, o Observed) []Failure {
	var out []Failure
	want := e.Status
	if want == "" {
		want = "succeeded"
	}
	if o.Status != want {
		msg := fmt.Sprintf("execution %s, want %s", o.Status, want)
		if o.Error != "" {
			msg += ": " + o.Error
		}
		out = append(out, Failure{Message: msg})
	}
	for _, id := range slices.Sorted(maps.Keys(e.Nodes)) {
		ne := e.Nodes[id]
		got := o.Nodes[id]
		if got == nil {
			got = &ObservedNode{}
		}
		if ne.Ran != nil && got.Ran != *ne.Ran {
			if *ne.Ran {
				out = append(out, Failure{Node: id, Message: "did not run"})
			} else {
				out = append(out, Failure{Node: id, Message: "ran, want not run"})
			}
		}
		if ne.Error != "" && !slices.ContainsFunc(got.Errors, func(s string) bool { return strings.Contains(s, ne.Error) }) {
			msg := fmt.Sprintf("no error containing %q", ne.Error)
			if len(got.Errors) > 0 {
				msg += "; errors: " + strings.Join(got.Errors, "; ")
			}
			out = append(out, Failure{Node: id, Message: msg})
		}
		for _, port := range slices.Sorted(maps.Keys(ne.Ports)) {
			if msg := checkPort(ne.Ports[port], got.Outputs[port]); msg != "" {
				out = append(out, Failure{Node: id, Port: port, Message: msg})
			}
		}
	}
	if e.State != nil && !subset(e.State, o.State) {
		out = append(out, Failure{Message: fmt.Sprintf("state is %s, want %s", compact(o.State), compact(e.State))})
	}
	return out
}

func checkPort(pe PortExpect, got []map[string]any) string {
	if pe.Count != nil && len(got) != *pe.Count {
		return fmt.Sprintf("%d items, want %d", len(got), *pe.Count)
	}
	if pe.Items == nil {
		return ""
	}
	if len(got) != len(pe.Items) {
		return fmt.Sprintf("%d items, want %d; got %s", len(got), len(pe.Items), compact(got))
	}
	exact := pe.Match != "subset"
	for i, want := range pe.Items {
		// Binary data is compared only where the expectation names it.
		wantJSON, wantBin, hasBin := splitBinary(want)
		gotJSON, gotBin, _ := splitBinary(got[i])
		ok := false
		if exact {
			ok = equal(wantJSON, gotJSON)
		} else {
			ok = subset(wantJSON, gotJSON)
		}
		if !ok {
			return fmt.Sprintf("item %d is %s, want %s", i, compact(got[i]), compact(want))
		}
		if hasBin {
			if msg := matchBinary(wantBin, gotBin, exact); msg != "" {
				return fmt.Sprintf("item %d: %s", i, msg)
			}
		}
	}
	return ""
}

// subset: every field of want is in got with an equal value.
func subset(want, got map[string]any) bool {
	for k, v := range want {
		g, ok := got[k]
		if !ok || !equal(v, g) {
			return false
		}
	}
	return true
}

// equal compares decoded JSON values; numbers compare by exact value.
func equal(a, b any) bool {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, ok := y[k]
			if !ok || !equal(v, w) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !equal(x[i], y[i]) {
				return false
			}
		}
		return true
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return false
		}
		r1, ok1 := new(big.Rat).SetString(string(x))
		r2, ok2 := new(big.Rat).SetString(string(y))
		return ok1 && ok2 && r1.Cmp(r2) == 0
	default:
		return a == b
	}
}

func compact(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	const limit = 300
	if len(b) > limit {
		return string(b[:limit]) + "…"
	}
	return string(b)
}
