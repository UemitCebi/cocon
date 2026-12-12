// Package sdk is the contract between the cocon engine and node
// implementations (ENGINE.md §7, ADR 0010). Built-in nodes, declarative nodes
// and (later) WASM plugins all implement Node.
package sdk

import (
	"context"
	"encoding/json"
	"iter"
	"log/slog"
)

// Item is the unit of data between nodes (ADR 0006).
type Item struct {
	JSON map[string]any `json:"json"`
	// Lineage points at the input items this item was derived from. The SDK
	// sets it for PerItem nodes; Batch nodes may set it explicitly.
	Lineage []ItemRef `json:"lineage,omitempty"`
}

// ItemRef addresses an item of the current node's input.
type ItemRef struct {
	Port  string `json:"port"`
	Index int    `json:"index"`
}

// NewItem builds an item from a JSON object.
func NewItem(json map[string]any) Item { return Item{JSON: json} }

// Kind classifies node types with special engine semantics.
type Kind int

const (
	KindAction Kind = iota
	KindTrigger
	KindLoop
)

// Port describes an input or output port.
type Port struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
}

// Description is the static metadata of a node type.
type Description struct {
	Type        string `json:"type"`    // "core.set"
	Version     int    `json:"version"` // 1
	DisplayName string `json:"displayName"`
	Description string `json:"description,omitempty"`
	Category    string `json:"category"` // trigger | action | transform | flow | util
	Kind        Kind   `json:"kind"`
	Inputs      []Port `json:"inputs"`
	Outputs     []Port `json:"outputs"`
	// Params is a JSON Schema (2020-12) for the node's parameters.
	Params json.RawMessage `json:"params,omitempty"`
	// RunAlways: run even without input items (Merge, Aggregate). Default:
	// skipped when there are no input items.
	RunAlways bool `json:"runAlways,omitempty"`
	// Idempotent: safe to re-run after a worker crash.
	Idempotent bool `json:"idempotent"`
	// Credentials lists the credential slots the node accepts.
	Credentials []CredentialSlot `json:"credentials,omitempty"`
}

// Node is a node type implementation.
type Node interface {
	Describe() Description
	Execute(ctx context.Context, in Input, out Output) error
}

// DynamicOutputs is implemented by node types whose output ports depend on
// their parameters (e.g. one port per Switch rule). The ports replace
// Description.Outputs for validation. params are the raw definition values.
type DynamicOutputs interface {
	OutputPorts(params map[string]any) ([]Port, error)
}

// ParamValidator is implemented by node types with rules beyond the JSON
// Schema, checked when a workflow is saved (e.g. "the SQL text must not
// contain expressions"). params are the raw definition values, expressions
// unevaluated.
type ParamValidator interface {
	ValidateParams(params map[string]any) error
}

// Input gives a node its input items, parameters and context.
type Input interface {
	// Items iterates the items of an input port in order.
	Items(port string) iter.Seq2[int, Item]
	// Count returns the number of items on an input port.
	Count(port string) int
	// Param returns a parameter value for an item, with expressions
	// evaluated for that item. ok is false when the parameter is not set.
	Param(name string, itemIndex int) (value any, ok bool, err error)
	// ParamInto decodes a parameter into dst (via JSON); a missing parameter leaves dst unchanged.
	ParamInto(name string, itemIndex int, dst any) error
	// Execution describes the run.
	Execution() ExecutionInfo
	// State is the node-private state saved by the previous run of this node
	// in the same loop instance (Loop nodes), or nil.
	State() json.RawMessage
	// Credential returns the decrypted credential assigned to a slot.
	// ErrNoCredential if the node has none for that slot.
	Credential(slot string) (Credential, error)
	Logger() *slog.Logger
}

// Output receives a node's results.
type Output interface {
	Emit(port string, item Item)
	// SetState saves node-private state for the next run (Loop nodes).
	SetState(state json.RawMessage)
	// LoopDone marks a Loop node's final run (it emitted on "done").
	LoopDone()
}

// ExecutionInfo identifies the run.
type ExecutionInfo struct {
	ExecutionID string
	WorkflowID  string
	Mode        string // execution mode, e.g. "manual"
	NodeID      string
	NodeName    string
	Scope       string
	Iteration   int // Loop nodes: 1-based iteration, else 0
	Attempt     int // 1-based retry attempt
	OnError     string
	// Vars are the workflow's static variables (settings.vars), the same
	// values expressions see as vars. Treat as read-only.
	Vars map[string]any
}

// IdempotencyKey is stable across attempts of the same run; pass it to APIs
// that deduplicate requests.
func (e ExecutionInfo) IdempotencyKey() string {
	return e.ExecutionID + ":" + e.NodeID + ":" + e.Scope
}
