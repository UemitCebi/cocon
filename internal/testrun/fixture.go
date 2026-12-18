// Package testrun runs workflow test fixtures (ADR 0028): it prepares a test
// copy of a workflow with pinned nodes, checks that nodes with side effects
// are pinned or explicitly live, and evaluates assertions on the result.
package testrun

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"cocon.xebi.io/internal/wfstate"
)

// Fixture is one test of a workflow (tests/<key>/<name>.json).
type Fixture struct {
	Description string `json:"description,omitempty"`
	// Trigger is the trigger node to start at; empty: the only trigger.
	Trigger string `json:"trigger,omitempty"`
	// Input is the trigger payload: an object or an array of objects.
	Input json.RawMessage `json:"input,omitempty"`
	// Pin maps node IDs to their output items per port; pinned nodes are
	// not executed.
	Pin map[string]map[string][]map[string]any `json:"pin,omitempty"`
	// Live lists nodes with side effects that may run for real.
	Live []string `json:"live,omitempty"`
	// Timeout bounds the run (Go duration, default 60s, at most 5m).
	Timeout string `json:"timeout,omitempty"`
	// State is the workflow state the run reads (ADR 0032); default empty.
	State  map[string]any `json:"state,omitempty"`
	Expect Expect         `json:"expect"`
}

// Expect holds the assertions.
type Expect struct {
	// Status is the expected execution status: succeeded (default) or failed.
	Status string                `json:"status,omitempty"`
	Nodes  map[string]NodeExpect `json:"nodes,omitempty"`
	// State: keys the workflow state must have after the run, as the run
	// would save it (subset match).
	State map[string]any `json:"state,omitempty"`
}

// NodeExpect holds the assertions on one node: ran, error, and per port
// (any other key) the output.
type NodeExpect struct {
	Ran   *bool
	Error string
	Ports map[string]PortExpect
}

// PortExpect asserts on the items a node emitted on a port.
type PortExpect struct {
	Count *int             `json:"count,omitempty"`
	Items []map[string]any `json:"items,omitempty"`
	// Match is exact (default) or subset.
	Match string `json:"match,omitempty"`
}

// UnmarshalJSON reads {"ran": …, "error": …, "<port>": {…}}.
func (n *NodeExpect) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	for k, v := range raw {
		switch k {
		case "ran":
			if err := json.Unmarshal(v, &n.Ran); err != nil {
				return fmt.Errorf("ran: %w", err)
			}
		case "error":
			if err := json.Unmarshal(v, &n.Error); err != nil {
				return fmt.Errorf("error: %w", err)
			}
		default:
			var p PortExpect
			if err := strictDecode(v, &p); err != nil {
				return fmt.Errorf("port %s: %w", k, err)
			}
			if p.Match != "" && p.Match != "exact" && p.Match != "subset" {
				return fmt.Errorf("port %s: match must be exact or subset", k)
			}
			if p.Count == nil && p.Items == nil {
				return fmt.Errorf("port %s: expect count or items", k)
			}
			if n.Ports == nil {
				n.Ports = map[string]PortExpect{}
			}
			n.Ports[k] = p
		}
	}
	return nil
}

// MarshalJSON writes the same shape.
func (n NodeExpect) MarshalJSON() ([]byte, error) {
	m := map[string]any{}
	for k, v := range n.Ports {
		m[k] = v
	}
	if n.Ran != nil {
		m["ran"] = *n.Ran
	}
	if n.Error != "" {
		m["error"] = n.Error
	}
	return json.Marshal(m)
}

// Default and maximum run time of a fixture.
const (
	DefaultTimeout = 60 * time.Second
	MaxTimeout     = 5 * time.Minute
)

// ParseFixture decodes a fixture strictly, with exact numbers.
func ParseFixture(data []byte) (*Fixture, error) {
	var f Fixture
	if err := strictDecode(data, &f); err != nil {
		return nil, fmt.Errorf("fixture: %w", err)
	}
	if f.Expect.Status != "" && f.Expect.Status != "succeeded" && f.Expect.Status != "failed" {
		return nil, errors.New("fixture: expect.status must be succeeded or failed")
	}
	if _, err := f.RunTimeout(); err != nil {
		return nil, err
	}
	if _, err := wfstate.Check(f.State); err != nil {
		return nil, fmt.Errorf("fixture: state: %w", err)
	}
	if inputHasBinary(f.Input) {
		return nil, fmt.Errorf("fixture: input: %s is not supported in trigger input; pin the node that reads the file", BinaryKey)
	}
	if err := checkPinnedBinary(f.Pin); err != nil {
		return nil, fmt.Errorf("fixture: %w", err)
	}
	if err := checkExpectedBinary(f.Expect); err != nil {
		return nil, fmt.Errorf("fixture: %w", err)
	}
	return &f, nil
}

// RunTimeout returns the fixture's timeout.
func (f *Fixture) RunTimeout() (time.Duration, error) {
	if f.Timeout == "" {
		return DefaultTimeout, nil
	}
	d, err := time.ParseDuration(f.Timeout)
	if err != nil || d <= 0 || d > MaxTimeout {
		return 0, fmt.Errorf("fixture: timeout must be a duration up to %s", MaxTimeout)
	}
	return d, nil
}

func strictDecode(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after JSON object")
	}
	return nil
}
