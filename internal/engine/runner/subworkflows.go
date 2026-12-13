package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/subworkflow"
	"cocon.xebi.io/pkg/sdk"
)

// children are the sub-workflow executions a run asked for (ADR 0024).
type children struct {
	workflowID uuid.UUID
	items      [][]sdk.Item
	ids        []uuid.UUID
	wait       bool
}

// StartChildren implements subworkflow.Starter. The children start when the
// run commits; with wait the run suspends until they finished.
func (o *output) StartChildren(workflowID string, items [][]sdk.Item, wait bool) ([]string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.children != nil {
		return nil, errors.New("a run starts sub-workflows only once")
	}
	id, err := uuid.Parse(workflowID)
	if err != nil {
		return nil, fmt.Errorf("workflowId %q is not a workflow ID", workflowID)
	}
	if len(items) == 0 || len(items) > subworkflow.MaxChildren {
		return nil, fmt.Errorf("a run starts 1 to %d sub-workflow executions, not %d", subworkflow.MaxChildren, len(items))
	}
	c := &children{workflowID: id, items: items, wait: wait}
	ids := make([]string, len(items))
	for i := range items {
		c.ids = append(c.ids, uuid.Must(uuid.NewV7()))
		ids[i] = c.ids[i].String()
	}
	o.children = c
	if wait {
		o.wait = &sdk.Wait{} // until the last child wakes the run
	}
	return ids, nil
}

// Children implements subworkflow.Reader.
func (in *input) Children(ctx context.Context) ([]subworkflow.Result, error) {
	rows, err := in.store.ChildResults(ctx, in.tenantID, in.runID)
	if err != nil {
		return nil, err
	}
	out := make([]subworkflow.Result, len(rows))
	for i, r := range rows {
		out[i] = subworkflow.Result{ExecutionID: r.ExecutionID.String(), Status: r.Status, Error: r.Error}
		if len(r.Items) > 0 {
			if out[i].Items, err = decodeItems(r.Items); err != nil {
				return nil, fmt.Errorf("runner: decode child output: %w", err)
			}
		}
	}
	return out, nil
}

// childParams validates the children of a run and builds their executions:
// the published version of a workflow in the parent's project, started at
// its workflow trigger, one level deeper. Problems with the target are
// permanent errors of the run.
func (e *Engine) childParams(ctx context.Context, c store.Claim, rc store.RunContext, ch *children) ([]store.StartParams, error) {
	depth := int(rc.Execution.Depth) + 1
	if depth > subworkflow.MaxDepth {
		return nil, sdk.WithCode(sdk.Permanent(fmt.Errorf("sub-workflows are nested deeper than %d levels", subworkflow.MaxDepth)), "subworkflow_depth")
	}
	invalid := func(format string, args ...any) error {
		return sdk.WithCode(sdk.Permanent(fmt.Errorf(format, args...)), "subworkflow_invalid")
	}
	parent, err := e.store.Workflow(ctx, c.TenantID, rc.Execution.WorkflowID)
	if err != nil {
		return nil, err
	}
	target, err := e.store.Workflow(ctx, c.TenantID, ch.workflowID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && target.ProjectID != parent.ProjectID) {
		return nil, invalid("workflow %s not found in this project", ch.workflowID)
	}
	if err != nil {
		return nil, err
	}
	if !target.PublishedVersionID.Valid {
		return nil, invalid("workflow %s is not published", ch.workflowID)
	}
	version := target.PublishedVersionID.String
	g, err := e.Graph(ctx, c.TenantID, target.ID, version)
	if err != nil {
		return nil, err
	}
	var trig *graph.Node
	for _, t := range g.Triggers {
		if t.Type.Name == subworkflow.TriggerType {
			if trig != nil {
				return nil, invalid("workflow %s has several %s nodes", ch.workflowID, subworkflow.TriggerType)
			}
			trig = t
		}
	}
	if trig == nil {
		return nil, invalid("workflow %s has no 'When Called by Another Workflow' trigger", ch.workflowID)
	}
	params := make([]store.StartParams, len(ch.items))
	for i, items := range ch.items {
		objs := make([]map[string]any, len(items))
		for j, it := range items {
			objs[j] = it.JSON
			if objs[j] == nil {
				objs[j] = map[string]any{}
			}
		}
		input, err := json.Marshal(objs)
		if err != nil {
			return nil, sdk.Permanent(fmt.Errorf("encode sub-workflow input: %w", err))
		}
		p, err := e.startParams(ctx, StartRequest{TenantID: c.TenantID, WorkflowID: target.ID, VersionID: version,
			TriggerNodeID: trig.ID, Input: input, Mode: "subworkflow", ExecutionID: ch.ids[i]})
		if err != nil {
			return nil, sdk.Permanent(err)
		}
		p.Depth = depth
		if ch.wait {
			p.Parent = &store.Parent{ExecutionID: c.ExecutionID, RunID: c.NodeRunID, Index: i}
		}
		params[i] = p
	}
	return params, nil
}

// cancelChildren cancels the live children of an execution, recursively.
// It runs after the parent's cancel committed (ADR 0024: no transaction
// locks two executions); a child that finishes meanwhile is skipped.
func (e *Engine) cancelChildren(ctx context.Context, tenantID, executionID uuid.UUID) error {
	ids, err := e.store.LiveChildren(ctx, tenantID, executionID)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := e.Cancel(ctx, tenantID, id); err != nil && !errors.Is(err, store.ErrExecutionFinished) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
