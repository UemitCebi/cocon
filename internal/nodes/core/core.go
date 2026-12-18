// Package core implements the built-in core nodes of slice 1 that need no
// expressions or credentials (ENGINE.md §8).
package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"cocon.xebi.io/pkg/sdk"
)

// All returns every core node type.
func All() []sdk.Node {
	return []sdk.Node{ManualTrigger{}, ScheduleTrigger{}, ErrorTrigger{}, WorkflowTrigger{}, ExecuteWorkflow{}, NoOp{}, Set{}, Merge{}, Loop{}, SplitOut{}, Aggregate{}, StopAndError{}, Wait{}, Approval{}, If{}, Filter{}, Switch{}, SetState{}, Dedupe{}}
}

var (
	main    = []sdk.Port{{Name: "main"}}
	noPorts = []sdk.Port{}
)

func schema(s string) json.RawMessage { return json.RawMessage(s) }

// ManualTrigger starts an execution with the payload given to the API: an
// object becomes one item, an array of objects becomes one item each. The
// engine materializes its output when starting the execution; it never runs
// on a worker.
type ManualTrigger struct{}

func (ManualTrigger) Describe() sdk.Description {
	return sdk.Description{Type: "core.manualTrigger", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Manual Trigger", Category: "trigger",
		Kind: sdk.KindTrigger, Inputs: noPorts, Outputs: main, Idempotent: true}
}

func (ManualTrigger) Execute(context.Context, sdk.Input, sdk.Output) error {
	return sdk.Permanent(errors.New("manual trigger is started by the engine, not executed"))
}

// ScheduleTrigger starts an execution at times given by a cron expression
// or a fixed interval, in the workflow's time zone, while the workflow is
// active (ADR 0023). The scheduler role starts it; it never runs on a
// worker. Its item has scheduledAt (the due run time, RFC 3339 UTC),
// firedAt and timezone.
type ScheduleTrigger struct{}

func (ScheduleTrigger) Describe() sdk.Description {
	return sdk.Description{Type: "core.scheduleTrigger", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Schedule", Category: "trigger",
		Description: "Starts the workflow on a cron schedule or at a fixed interval, in the workflow's time zone.",
		Kind:        sdk.KindTrigger, Inputs: noPorts, Outputs: main, Idempotent: true,
		Params: schema(`{"type":"object","properties":{
			"cron":{"type":"string","description":"5 fields (minute hour day-of-month month day-of-week) or @hourly, @daily, @weekly, @monthly, @yearly"},
			"interval":{"type":"string","description":"Go duration, at least 1m, e.g. 15m or 2h"},
			"overlap":{"type":"string","enum":["skip","allow"],"default":"skip"}},
			"additionalProperties":false}`)}
}

func (ScheduleTrigger) Execute(context.Context, sdk.Input, sdk.Output) error {
	return sdk.Permanent(errors.New("the schedule trigger is started by the scheduler, not executed"))
}

// ErrorTrigger starts a workflow that is named as error workflow
// (settings.errorWorkflow) of another workflow in the same project, when an
// execution of that workflow fails (ADR 0024). The scheduler starts it; it
// never runs on a worker. Its item has execution (id, workflowId,
// versionId, mode, error, lastNodeExecuted, url) and workflow (id, name).
type ErrorTrigger struct{}

func (ErrorTrigger) Describe() sdk.Description {
	return sdk.Description{Type: "core.errorTrigger", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Error Trigger", Category: "trigger",
		Description: "Starts the workflow when a workflow that names it as error workflow fails.",
		Kind:        sdk.KindTrigger, Inputs: noPorts, Outputs: main, Idempotent: true}
}

func (ErrorTrigger) Execute(context.Context, sdk.Input, sdk.Output) error {
	return sdk.Permanent(errors.New("the error trigger is started by the scheduler, not executed"))
}

// NoOp passes all items through.
type NoOp struct{}

func (NoOp) Describe() sdk.Description {
	return sdk.Description{Type: "core.noop", Version: 1, Mode: sdk.ModeBatch, DisplayName: "No Operation", Category: "util",
		Inputs: main, Outputs: main, Idempotent: true}
}

func (NoOp) Execute(_ context.Context, in sdk.Input, out sdk.Output) error {
	for i, it := range in.Items("main") {
		out.Emit("main", sdk.Item{JSON: it.JSON, Binary: it.Binary, Lineage: []sdk.ItemRef{{Port: "main", Index: i}}})
	}
	return nil
}

// Set assigns fields on every item. Param "fields" is an object of field
// name → value; "keepOtherFields" (default true) keeps the existing fields.
type Set struct{}

func (Set) Describe() sdk.Description {
	return sdk.Description{Type: "core.set", Version: 1, Mode: sdk.ModePerItem, DisplayName: "Edit Fields (Set)", Category: "transform",
		Inputs: main, Outputs: main, Idempotent: true,
		Params: schema(`{"type":"object","properties":{"fields":{"type":"object","description":"field -> value; a value that is a single expression keeps its type (numbers, booleans, arrays, objects, null)"},"keepOtherFields":{"type":"boolean","default":true,"description":"false outputs only the fields set here"}}}`)}
}

func (Set) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	return sdk.PerItem(ctx, in, out, func(_ context.Context, in sdk.Input, i int, it sdk.Item) ([]sdk.Item, error) {
		keep := true
		if err := in.ParamInto("keepOtherFields", i, &keep); err != nil {
			return nil, sdk.Permanent(err)
		}
		var fields map[string]any
		if err := in.ParamInto("fields", i, &fields); err != nil {
			return nil, sdk.Permanent(err)
		}
		res := map[string]any{}
		if keep {
			for k, v := range it.JSON {
				res[k] = v
			}
		}
		for k, v := range fields {
			res[k] = v
		}
		return []sdk.Item{{JSON: res, Binary: it.Binary}}, nil
	})
}

// Merge appends the items of input1, then input2. It runs even when one
// side delivers nothing.
type Merge struct{}

func (Merge) Describe() sdk.Description {
	return sdk.Description{Type: "core.merge", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Merge", Category: "flow",
		Inputs: []sdk.Port{{Name: "input1"}, {Name: "input2"}}, Outputs: main, RunAlways: true, Idempotent: true,
		Params: schema(`{"type":"object","properties":{"mode":{"enum":["append"],"default":"append"}}}`)}
}

func (Merge) Execute(_ context.Context, in sdk.Input, out sdk.Output) error {
	for _, port := range []string{"input1", "input2"} {
		for i, it := range in.Items(port) {
			out.Emit("main", sdk.Item{JSON: it.JSON, Binary: it.Binary, Lineage: []sdk.ItemRef{{Port: port, Index: i}}})
		}
	}
	return nil
}

// SplitOut turns an array field into one item per element. Objects are used
// as the item; other values become {"<field>": value}. Emitted items keep
// the binary data of the item they come from; with binaryFromField, each
// gets only the file its element names, as "data" (ADR 0043).
type SplitOut struct{}

func (SplitOut) Describe() sdk.Description {
	return sdk.Description{Type: "core.splitOut", Version: 1, Mode: sdk.ModePerItem, DisplayName: "Split Out", Category: "transform",
		Inputs: main, Outputs: main, Idempotent: true,
		Params: schema(`{"type":"object","required":["field"],"properties":{"field":{"type":"string"},
			"binaryFromField":{"type":"string","description":"a field of each element that names one of the item's binary data (e.g. field for imap.read attachments); each item then carries only that file, as data. Default: every item keeps all of the item's binary data."}}}`)}
}

func (SplitOut) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	return sdk.PerItem(ctx, in, out, func(_ context.Context, in sdk.Input, i int, it sdk.Item) ([]sdk.Item, error) {
		var field string
		if err := in.ParamInto("field", i, &field); err != nil || field == "" {
			return nil, sdk.Permanent(fmt.Errorf("parameter field is required"))
		}
		raw, ok := it.JSON[field]
		if !ok {
			return nil, nil
		}
		arr, ok := raw.([]any)
		if !ok {
			return nil, sdk.Permanent(fmt.Errorf("field %q is not an array", field))
		}
		var from string
		if err := in.ParamInto("binaryFromField", i, &from); err != nil {
			return nil, sdk.Permanent(fmt.Errorf("parameter binaryFromField: %w", err))
		}
		res := make([]sdk.Item, 0, len(arr))
		for k, v := range arr {
			obj, isObj := v.(map[string]any)
			if !isObj {
				obj = map[string]any{field: v}
			}
			item := sdk.Item{JSON: obj, Binary: it.Binary}
			if from != "" {
				name, _ := obj[from].(string)
				ref, ok := it.Binary[name]
				if !ok {
					return nil, sdk.Permanent(fmt.Errorf("%s[%d].%s: the item has no binary data %q", field, k, from, name))
				}
				item.Binary = map[string]sdk.BlobRef{"data": ref}
			}
			res = append(res, item)
		}
		return res, nil
	})
}

// Aggregate collects all items into one item {"<field>": [json, ...]}.
type Aggregate struct{}

func (Aggregate) Describe() sdk.Description {
	return sdk.Description{Type: "core.aggregate", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Aggregate", Category: "transform",
		Inputs: main, Outputs: main, RunAlways: true, Idempotent: true,
		Params: schema(`{"type":"object","properties":{"field":{"type":"string","default":"items"}}}`)}
}

func (Aggregate) Execute(_ context.Context, in sdk.Input, out sdk.Output) error {
	field := "items"
	if err := in.NodeParamInto("field", &field); err != nil {
		return sdk.Permanent(err)
	}
	all := make([]any, 0, in.Count("main"))
	lineage := make([]sdk.ItemRef, 0, in.Count("main"))
	for i, it := range in.Items("main") {
		all = append(all, it.JSON)
		lineage = append(lineage, sdk.ItemRef{Port: "main", Index: i})
	}
	out.Emit("main", sdk.Item{JSON: map[string]any{field: all}, Lineage: lineage})
	return nil
}

// StopAndError fails the execution with a configured message.
type StopAndError struct{}

func (StopAndError) Describe() sdk.Description {
	return sdk.Description{Type: "core.stopAndError", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Stop and Error", Category: "flow",
		Inputs: main, Outputs: noPorts, Idempotent: true,
		Params: schema(`{"type":"object","properties":{"message":{"type":"string"}}}`)}
}

func (StopAndError) Execute(_ context.Context, in sdk.Input, _ sdk.Output) error {
	// The message is evaluated for the first input item (the item the node
	// stops on), so it can name it: "order {{ json.id }} is invalid".
	msg := "workflow stopped"
	if in.Count("main") == 0 {
		_ = in.NodeParamInto("message", &msg)
	}
	for i := range in.Items("main") {
		_ = in.ParamInto("message", i, &msg)
		break
	}
	return sdk.Permanent(errors.New(msg))
}
