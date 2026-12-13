// Package subworkflow is the contract between the Execute Sub-Workflow node
// and the runner (ADR 0024). It is internal: sub-workflows are a core
// feature, not part of the public node SDK.
package subworkflow

import (
	"context"
	"encoding/json"

	"cocon.xebi.io/pkg/sdk"
)

const (
	// MaxChildren is the most child executions one node run may start.
	MaxChildren = 100
	// MaxDepth is the deepest nesting of sub-workflows.
	MaxDepth = 10
	// WakeChildren is the resume reason of a run whose children finished.
	WakeChildren sdk.WakeReason = "children"
	// TriggerType is the node type a sub-workflow starts at.
	TriggerType = "core.workflowTrigger"
)

// Starter is implemented by the runner's sdk.Output.
type Starter interface {
	// StartChildren starts one execution of the published version of
	// workflowID per element of children, with those items as trigger
	// output, when the run commits. With wait the run then suspends until
	// all children finished. It returns the children's execution IDs.
	StartChildren(workflowID string, children [][]sdk.Item, wait bool) ([]string, error)
}

// Result is the outcome of one child execution.
type Result struct {
	ExecutionID string
	Status      string // succeeded | failed | cancelled
	Items       []sdk.Item
	Error       json.RawMessage
}

// Reader is implemented by the runner's sdk.Input.
type Reader interface {
	// Children returns the results of the run's children in start order.
	Children(ctx context.Context) ([]Result, error)
}
