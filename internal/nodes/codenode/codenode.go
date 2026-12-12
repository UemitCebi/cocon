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
	if err := c.ValidateParams(map[string]any{"code": code, "mode": mode}); err != nil {
		return sdk.Permanent(err)
	}
	info := in.Execution()
	execution := map[string]any{
		"id": info.ExecutionID, "workflowId": info.WorkflowID, "mode": info.Mode,
		"nodeName": info.NodeName, "attempt": info.Attempt,
	}
	run := func(ctx context.Context, m Mode, items []map[string]any) ([]map[string]any, error) {
		res, err := c.sandbox.Run(ctx, code, Input{Mode: m, Items: items, Vars: info.Vars, Execution: execution}, c.limits)
		for _, l := range res.Logs {
			in.Logger().Info(l, "source", "console")
		}
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr // cancelled or the node timeout: the engine decides
			}
			return nil, sdk.Permanent(err)
		}
		return res.Items, nil
	}

	if Mode(mode) == ModePerItem {
		return sdk.PerItem(ctx, in, out, func(ctx context.Context, _ sdk.Input, _ int, item sdk.Item) ([]sdk.Item, error) {
			res, err := run(ctx, ModePerItem, []map[string]any{item.JSON})
			if err != nil {
				return nil, err
			}
			return toItems(res), nil
		})
	}
	var items []map[string]any
	for _, it := range in.Items("main") {
		items = append(items, it.JSON)
	}
	res, err := run(ctx, ModeBatch, items)
	if err != nil {
		return err
	}
	// Same number of items in and out: assume 1:1 (the usual map), so
	// downstream nodes can pair items. Otherwise no lineage.
	oneToOne := len(res) == len(items)
	for i, it := range toItems(res) {
		if oneToOne {
			it.Lineage = []sdk.ItemRef{{Port: "main", Index: i}}
		}
		out.Emit("main", it)
	}
	return nil
}

func toItems(objs []map[string]any) []sdk.Item {
	items := make([]sdk.Item, len(objs))
	for i, o := range objs {
		items[i] = sdk.Item{JSON: o}
	}
	return items
}
