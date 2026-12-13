package testrun

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"

	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
)

// PinnedType is the node type that stands in for pinned nodes in test runs.
const PinnedType = "test.pinned@1"

// Pinned emits fixed items (ADR 0028). Params: "ports" lists the output
// ports of the node it replaces; "data" is the base64 of a JSON object
// port → items, so that pinned strings are never read as expressions.
type Pinned struct{}

var _ sdk.DynamicOutputs = Pinned{}

func (Pinned) Describe() sdk.Description {
	return sdk.Description{Type: "test.pinned", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Pinned (test)", Category: "util",
		Description: "Stands in for a pinned node in test runs.",
		Inputs:      []sdk.Port{{Name: "main"}}, Idempotent: true,
		Params: json.RawMessage(`{"type":"object","required":["ports","data"],"properties":{
			"ports":{"type":"array","items":{"type":"string"}},"data":{"type":"string"}}}`)}
}

// OutputPorts implements sdk.DynamicOutputs.
func (Pinned) OutputPorts(params map[string]any) ([]sdk.Port, error) {
	raw, _ := params["ports"].([]any)
	ports := make([]sdk.Port, 0, len(raw))
	for _, p := range raw {
		name, ok := p.(string)
		if !ok {
			return nil, fmt.Errorf("ports must be strings")
		}
		ports = append(ports, sdk.Port{Name: name})
	}
	return ports, nil
}

func (Pinned) Execute(_ context.Context, in sdk.Input, out sdk.Output) error {
	var ports []string
	var data string
	if err := in.NodeParamInto("ports", &ports); err != nil {
		return sdk.Permanent(err)
	}
	if err := in.NodeParamInto("data", &data); err != nil {
		return sdk.Permanent(err)
	}
	items, err := decodePinned(data)
	if err != nil {
		return sdk.Permanent(err)
	}
	for _, port := range ports {
		for _, it := range items[port] {
			out.Emit(port, sdk.Item{JSON: it})
		}
	}
	return nil
}

func encodePinned(items map[string][]map[string]any) (string, error) {
	b, err := json.Marshal(items)
	return base64.StdEncoding.EncodeToString(b), err
}

func decodePinned(data string) (map[string][]map[string]any, error) {
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, fmt.Errorf("pinned data: %w", err)
	}
	var items map[string][]map[string]any
	if err := strictDecode(b, &items); err != nil {
		return nil, fmt.Errorf("pinned data: %w", err)
	}
	return items, nil
}

// RejectPinned reports pinned nodes in a workflow outside test runs: the
// type exists only for them (ADR 0028).
func RejectPinned(def *workflow.Definition) workflow.Issues {
	var out workflow.Issues
	for i, n := range def.Nodes {
		if n.Type == PinnedType {
			out = append(out, workflow.Issue{Severity: workflow.SeverityError, Code: workflow.CodeUnknownType,
				Path: fmt.Sprintf("nodes[%d].type", i), Message: PinnedType + " is only used by test runs"})
		}
	}
	return out
}

func hasPort(ports []string, p string) bool { return slices.Contains(ports, p) }
