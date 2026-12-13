package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"cocon.xebi.io/internal/subworkflow"
	"cocon.xebi.io/pkg/sdk"
)

// WorkflowTrigger is where a sub-workflow starts: its items are the items
// the calling Execute Sub-Workflow node passed (ADR 0024). The engine
// creates its run; it never runs on a worker.
type WorkflowTrigger struct{}

func (WorkflowTrigger) Describe() sdk.Description {
	return sdk.Description{Type: subworkflow.TriggerType, Version: 1, Mode: sdk.ModeBatch, DisplayName: "When Called by Another Workflow",
		Category: "trigger", Description: "Starts the workflow from an Execute Sub-Workflow node of a workflow in the same project.",
		Kind: sdk.KindTrigger, Inputs: noPorts, Outputs: main, Idempotent: true}
}

func (WorkflowTrigger) Execute(context.Context, sdk.Input, sdk.Output) error {
	return sdk.Permanent(errors.New("the workflow trigger is started by the engine, not executed"))
}

// ExecuteWorkflow runs the published version of another workflow of the
// same project with the node's items: all in one child execution (mode
// once) or one child per item (perItem). With wait (default) the run
// suspends durably until the children finished and emits their last node's
// main output; a failed child fails the node. Without wait it emits the
// children's execution IDs.
type ExecuteWorkflow struct{}

func (ExecuteWorkflow) Describe() sdk.Description {
	return sdk.Description{Type: "core.executeWorkflow", Version: 1, Mode: sdk.ModeBatch, DisplayName: "Execute Sub-Workflow", Category: "flow",
		Description: "Runs another workflow of the same project and returns its result.",
		Inputs:      main, Outputs: main, Idempotent: true,
		Params: schema(`{"type":"object","required":["workflowId"],"properties":{
			"workflowId":{"type":"string","description":"ID of a published workflow in the same project with a 'When Called by Another Workflow' trigger"},
			"mode":{"type":"string","enum":["once","perItem"],"default":"once","description":"once: one execution with all items; perItem: one execution per item"},
			"wait":{"type":"boolean","default":true,"description":"wait for the result (durably); otherwise emit the started execution IDs"}},
			"additionalProperties":false}`)}
}

type executeParams struct {
	WorkflowID string `json:"workflowId"`
	Mode       string `json:"mode"`
	Wait       *bool  `json:"wait"`
}

func (ExecuteWorkflow) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	var p executeParams
	for _, name := range []string{"workflowId", "mode", "wait"} {
		v, ok, err := in.NodeParam(name)
		if err != nil {
			return sdk.Permanent(err)
		}
		if !ok {
			continue
		}
		b, _ := json.Marshal(map[string]any{name: v})
		if err := json.Unmarshal(b, &p); err != nil {
			return sdk.Permanent(fmt.Errorf("parameter %s: %w", name, err))
		}
	}
	if r, ok := sdk.Resumed(in); ok && r.Reason == subworkflow.WakeChildren {
		return collectChildren(ctx, in, out, p.Mode == "perItem")
	}
	wait := p.Wait == nil || *p.Wait
	starter, ok := out.(subworkflow.Starter)
	if !ok {
		return sdk.Permanent(fmt.Errorf("%w: sub-workflows need the cocon runner", sdk.ErrUnsupported))
	}
	var items []sdk.Item
	for _, it := range in.Items("main") {
		items = append(items, sdk.Item{JSON: it.JSON, Binary: it.Binary})
	}
	if len(items) == 0 {
		return nil
	}
	var children [][]sdk.Item
	if p.Mode == "perItem" {
		for _, it := range items {
			children = append(children, []sdk.Item{it})
		}
	} else {
		children = [][]sdk.Item{items}
	}
	ids, err := starter.StartChildren(p.WorkflowID, children, wait)
	if err != nil {
		return sdk.Permanent(err)
	}
	if !wait {
		for i, id := range ids {
			it := sdk.NewItem(map[string]any{"executionId": id})
			if p.Mode == "perItem" {
				it.Lineage = []sdk.ItemRef{{Port: "main", Index: i}}
			}
			out.Emit("main", it)
		}
	}
	return nil
}

// collectChildren emits the children's output after they finished.
func collectChildren(ctx context.Context, in sdk.Input, out sdk.Output, perItem bool) error {
	reader, ok := in.(subworkflow.Reader)
	if !ok {
		return sdk.Permanent(fmt.Errorf("%w: sub-workflows need the cocon runner", sdk.ErrUnsupported))
	}
	results, err := reader.Children(ctx)
	if err != nil {
		return err // retryable: a database error
	}
	for _, r := range results {
		if r.Status != "succeeded" {
			msg := fmt.Sprintf("sub-workflow execution %s %s", r.ExecutionID, r.Status)
			var e struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(r.Error, &e) == nil && e.Message != "" {
				msg += ": " + e.Message
			}
			return sdk.WithCode(sdk.Permanent(errors.New(msg)), "subworkflow_failed")
		}
	}
	for i, r := range results {
		for _, it := range r.Items {
			it.Lineage = nil
			if perItem {
				it.Lineage = []sdk.ItemRef{{Port: "main", Index: i}}
			}
			out.Emit("main", it)
		}
	}
	return nil
}
