// Package codenode implements the Code node (core.code@1): user JavaScript
// run in a QuickJS sandbox, one fresh VM per invocation (ENGINE.md §7.2,
// ADR 0015).
package codenode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"cocon.xebi.io/pkg/sdk"
)

// Code is the core.code@1 node.
type Code struct {
	sandbox Sandbox
	limits  Limits
}

// New returns the node with the QuickJS sandbox and default limits.
func New() *Code { return &Code{sandbox: QuickJS{}, limits: DefaultLimits} }

// NewWith returns the node with a custom sandbox and limits (tests).
func NewWith(sb Sandbox, lim Limits) *Code { return &Code{sandbox: sb, limits: lim} }

var mainPort = []sdk.Port{{Name: "main"}}

func (*Code) Describe() sdk.Description {
	return sdk.Description{Type: "core.code", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Code", Category: "transform",
		Description: "Runs JavaScript over the items: once for all items (batch) or once per item.",
		Inputs:      mainPort, Outputs: mainPort,
		Idempotent: true, // no host access: the same input gives the same output
		Params: json.RawMessage(`{"type":"object","required":["code"],"properties":{
			"mode":{"enum":["batch","perItem"],"default":"batch"},
			"readBinary":{"enum":["text","base64"],"description":"load the content of the items' binary data as item.binary.<name>.data (at most 8 MiB per run); without it code sees only id, fileName, mimeType and size"},
			"code":{"type":"string"}}}`),
	}
}

// ValidateParams rejects bad params when the workflow is saved. The code is
// taken literally: {{ }} would be compiled as an expression, so it is refused.
func (*Code) ValidateParams(params map[string]any) error {
	code, ok := params["code"].(string)
	if !ok || strings.TrimSpace(code) == "" {
		return errors.New("code is required")
	}
	if strings.Contains(code, "{{") {
		return errors.New(`code must not contain "{{" (expressions are not evaluated in code; use items, $vars and $execution, or write "{ {")`)
	}
	if r, ok := params["readBinary"]; ok && r != nil && r != "" {
		if s, _ := r.(string); s != "text" && s != "base64" {
			return errors.New(`readBinary must be "text" or "base64"`)
		}
	}
	if m, ok := params["mode"]; ok {
		if s, _ := m.(string); s != string(ModeBatch) && s != string(ModePerItem) {
			return fmt.Errorf("mode must be %q or %q", ModeBatch, ModePerItem)
		}
	}
	return nil
}

func (c *Code) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	var code string
	mode := string(ModeBatch)
	if err := in.NodeParamInto("code", &code); err != nil {
		return sdk.Permanent(err)
	}
	if _, ok, _ := in.NodeParam("mode"); ok {
		if err := in.NodeParamInto("mode", &mode); err != nil {
			return sdk.Permanent(err)
		}
	}
	var readBinary string
	if err := in.NodeParamInto("readBinary", &readBinary); err != nil {
		return sdk.Permanent(err)
	}
	if err := c.ValidateParams(map[string]any{"code": code, "mode": mode, "readBinary": readBinary}); err != nil {
		return sdk.Permanent(err)
	}
	info := in.Execution()
	execution := map[string]any{
		"id": info.ExecutionID, "workflowId": info.WorkflowID, "mode": info.Mode,
		"nodeName": info.NodeName, "attempt": info.Attempt,
	}
	budget := int64(MaxReadBinary)
	run := func(ctx context.Context, m Mode, in sdk.Input, items []sdk.Item) ([]sdk.Item, error) {
		views, err := binaryView(ctx, in, items, readBinary, &budget)
		if err != nil {
			return nil, err
		}
		jsons := make([]map[string]any, len(items))
		for i, it := range items {
			jsons[i] = it.JSON
		}
		res, err := c.sandbox.Run(ctx, code, Input{Mode: m, Items: jsons, Binary: views, Vars: info.Vars, Execution: execution}, c.limits)
		for _, l := range res.Logs {
			in.Logger().Info(l, "source", "console")
		}
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr // cancelled or the node timeout: the engine decides
			}
			return nil, sdk.Permanent(err)
		}
		return toItems(res, knownBlobs(items))
	}

	if Mode(mode) == ModePerItem {
		return sdk.PerItem(ctx, in, out, func(ctx context.Context, in sdk.Input, _ int, item sdk.Item) ([]sdk.Item, error) {
			return run(ctx, ModePerItem, in, []sdk.Item{item})
		})
	}
	var items []sdk.Item
	for _, it := range in.Items("main") {
		items = append(items, it)
	}
	res, err := run(ctx, ModeBatch, in, items)
	if err != nil {
		return err
	}
	// Same number of items in and out: assume 1:1 (the usual map), so
	// downstream nodes can pair items. Otherwise no lineage.
	oneToOne := len(res) == len(items)
	for i, it := range res {
		if oneToOne {
			it.Lineage = []sdk.ItemRef{{Port: "main", Index: i}}
		}
		out.Emit("main", it)
	}
	return nil
}

func toItems(res Result, known map[string]sdk.BlobRef) ([]sdk.Item, error) {
	items := make([]sdk.Item, len(res.Items))
	for i, o := range res.Items {
		items[i] = sdk.Item{JSON: o}
		if i < len(res.Binary) {
			b, err := outputBinary(res.Binary[i], known, i)
			if err != nil {
				return nil, err
			}
			items[i].Binary = b
		}
	}
	return items, nil
}
