// Package sdk is the contract between the cocon engine and node
// implementations (ENGINE.md §7, ADR 0010). Built-in nodes, declarative nodes
// and (later) WASM plugins all implement Node.
//
// # Values
//
// Nodes see one value domain (ADR 0022) in item JSON, parameters (literal or
// computed by an expression), node state and credentials: nil, bool, string,
// json.Number, []any and map[string]any. Numbers are always json.Number,
// exact; use Int64 and Float64 to convert. Nodes may emit any value that
// encodes to JSON; downstream nodes see it decoded into this domain.
//
// # Stability
//
// The SDK is v0: it may still change, and changes are listed in the release
// notes. Input and Output are implemented by the engine and by sdktest only;
// they may gain methods, so test doubles should embed *sdktest.Input instead
// of implementing Input from scratch. New optional behaviour is added as
// optional interfaces on the node type (like DynamicOutputs).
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
	// Binary holds references to binary data (files) by name, e.g. "data".
	// The bytes live in the engine's blob store (see PutBlob, OpenBlob).
	Binary map[string]BlobRef `json:"binary,omitempty"`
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

// Kind classifies node types with special engine semantics. The zero value
// means KindAction.
type Kind string

const (
	KindAction  Kind = "action"
	KindTrigger Kind = "trigger"
	KindLoop    Kind = "loop"
)

// Mode tells editors how a node processes its input: ModePerItem nodes handle
// one item at a time (and their parameters may differ per item), ModeBatch
// nodes see all items at once. The zero value means ModePerItem.
type Mode string

const (
	ModePerItem Mode = "perItem"
	ModeBatch   Mode = "batch"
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
	Kind        Kind   `json:"kind,omitempty"`
	Mode        Mode   `json:"mode,omitempty"`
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
	// Items iterates the items of an input port in order. It may be ranged
	// more than once.
	Items(port string) iter.Seq2[int, Item]
	// Count returns the number of items on an input port.
	Count(port string) int
	// Param returns a parameter value for the item being processed, with
	// expressions evaluated for that item. itemIndex must be the index of the
	// item the node is handling now (as yielded by Items on the first input
	// port); the engine may stream items later and keep only that one. ok is
	// false when the parameter is not set.
	Param(name string, itemIndex int) (value any, ok bool, err error)
	// ParamInto decodes Param into dst (via JSON); a missing parameter leaves dst unchanged.
	ParamInto(name string, itemIndex int, dst any) error
	// NodeParam returns a parameter that does not depend on an item (batch
	// size, a field name, code). Expressions are evaluated without an item:
	// json is empty, vars and execution are set.
	NodeParam(name string) (value any, ok bool, err error)
	// NodeParamInto decodes NodeParam into dst; a missing parameter leaves dst unchanged.
	NodeParamInto(name string, dst any) error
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
	// Emit appends an item to an output port. Lineage must refer to items of
	// this run's input ports; an invalid reference fails the run.
	Emit(port string, item Item)
	// SetState saves node-private state for the next run (Loop nodes).
	SetState(state json.RawMessage)
	// LoopDone marks a Loop node's final run (it emitted on "done").
	LoopDone()
}

// ExecutionInfo identifies the run.
type ExecutionInfo struct {
	ExecutionID string `json:"executionId"`
	WorkflowID  string `json:"workflowId"`
	Mode        string `json:"mode"` // execution mode, e.g. "manual"
	NodeID      string `json:"nodeId"`
	NodeName    string `json:"nodeName"`
	Scope       string `json:"scope"`
	Iteration   int    `json:"iteration"` // Loop nodes: 1-based iteration, else 0
	Attempt     int    `json:"attempt"`   // 1-based retry attempt
	OnError     string `json:"onError"`
	// Vars are the workflow's static variables (settings.vars), the same
	// values expressions see as vars. Treat as read-only.
	Vars map[string]any `json:"vars,omitempty"`
	// ResumeURL wakes this execution's resumable waits when the waiting
	// node's id is appended ("<ResumeURL>/<node id>"); empty if the engine
	// has none.
	ResumeURL string `json:"resumeUrl,omitempty"`
}

// IdempotencyKey is stable across attempts of the same run; pass it to APIs
// that deduplicate requests.
func (e ExecutionInfo) IdempotencyKey() string {
	return e.ExecutionID + ":" + e.NodeID + ":" + e.Scope
}
