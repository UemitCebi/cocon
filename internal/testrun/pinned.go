package testrun

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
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

func (Pinned) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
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
			item, err := pinnedItem(ctx, in, it)
			if err != nil {
				return err
			}
			out.Emit(port, item)
		}
	}
	return nil
}

// pinnedItem turns a pinned item into an sdk.Item; its $binary entries are
// stored in the blob store (ADR 0042).
func pinnedItem(ctx context.Context, in sdk.Input, it map[string]any) (sdk.Item, error) {
	rest, v, ok := splitBinary(it)
	if !ok {
		return sdk.Item{JSON: it}, nil
	}
	specs, err := parseBinary(v)
	if err != nil {
		return sdk.Item{}, sdk.Permanent(err)
	}
	item := sdk.Item{JSON: rest, Binary: map[string]sdk.BlobRef{}}
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		s := specs[name]
		c, err := s.content()
		if err != nil {
			return sdk.Item{}, sdk.Permanent(err)
		}
		ref, err := sdk.PutBlob(ctx, in, bytes.NewReader(c), sdk.BlobMeta{MimeType: s.MimeType, FileName: s.FileName})
		if err != nil {
			return sdk.Item{}, fmt.Errorf("pinned binary data %q: %w", name, err)
		}
		item.Binary[name] = ref
	}
	return item, nil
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
