package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/crystallize"
	"cocon.xebi.io/internal/deploy"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/testrun"
	"cocon.xebi.io/internal/workflow"
)

// ProposalRequest asks for a workflow draft made from traces
// (POST /v1/projects/{id}/proposals, ADR 0045 step 2).
type ProposalRequest struct {
	Task string `json:"task"`
	// Traces names succeeded traces of the task; default: the latest 10.
	Traces []uuid.UUID `json:"traces,omitempty"`
}

// proposeWorkflow builds a draft with fixtures from the succeeded traces of
// a task. It saves nothing. The answer holds the traces' data, so it needs
// execution:read besides workflow:write.
func (h *handlers) proposeWorkflow(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	var req ProposalRequest
	if err == nil {
		err = decode(r, &req)
	}
	for _, perm := range []auth.Permission{auth.WorkflowWrite, auth.ExecutionRead} {
		if err == nil {
			_, err = h.auth.Authorize(r.Context(), p, project, perm)
		}
	}
	if err == nil && p.LimitedToWorkflows() {
		err = auth.ErrForbidden
	}
	var traces []store.Trace
	if err == nil {
		traces, err = h.proposalTraces(r.Context(), p.TenantID, project, req)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	current, creds, err := h.store.DeployState(r.Context(), p.TenantID, project)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	loaded := make([]crystallize.Trace, len(traces))
	for i, t := range traces {
		if loaded[i], err = h.loadTrace(r.Context(), p.TenantID, t, creds); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	taken := map[string]bool{}
	for _, c := range current {
		taken[c.Key] = true
	}
	base := crystallize.SuggestKey(req.Task)
	key := freeKey(base, taken)
	prop, err := crystallize.Propose(req.Task, key, loaded)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if prop.Definition != nil {
		if key != base {
			prop.Report.Warnings = append(prop.Report.Warnings, fmt.Sprintf("the project already has a workflow %q; to improve it, deploy the draft under that key instead of %q", base, key))
		}
		// Validate the draft as a deploy would, so the agent sees what to fix.
		raw, err := json.Marshal(prop.Definition)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		plan, err := deploy.MakePlan(deploy.Request{Workflows: []deploy.Item{{Key: key, Definition: raw}}, DryRun: true}, current, creds, h.issuesOf)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		if issues := plan.Entries[0].Issues; len(issues) > 0 {
			prop.Issues = issues
		}
	}
	writeJSON(w, http.StatusOK, prop)
}

// proposalTraces picks the traces of a proposal, newest first.
func (h *handlers) proposalTraces(ctx context.Context, tenant, project uuid.UUID, req ProposalRequest) ([]store.Trace, error) {
	if !taskPattern.MatchString(req.Task) {
		return nil, &badRequest{msg: "task is the name the traces were recorded under"}
	}
	if len(req.Traces) == 0 {
		return h.store.SucceededTraces(ctx, tenant, project, req.Task, crystallize.DefaultTraces)
	}
	if len(req.Traces) > crystallize.MaxTraces {
		return nil, &badRequest{msg: fmt.Sprintf("at most %d traces", crystallize.MaxTraces)}
	}
	found, err := h.store.TracesByID(ctx, tenant, project, req.Traces)
	if err != nil {
		return nil, err
	}
	for _, id := range req.Traces {
		i := slices.IndexFunc(found, func(t store.Trace) bool { return t.ID == id })
		if i < 0 || found[i].Task != req.Task || found[i].Status != store.TraceSucceeded {
			return nil, &badRequest{msg: "trace " + id.String() + " is not a succeeded trace of task " + req.Task}
		}
	}
	return found, nil
}

// loadTrace loads a trace's calls. A trace whose data is gone is returned
// with the reason instead of an error.
func (h *handlers) loadTrace(ctx context.Context, tenant uuid.UUID, t store.Trace, creds map[string]string) (crystallize.Trace, error) {
	out := crystallize.Trace{ID: t.ID}
	_, execs, err := h.store.Trace(ctx, tenant, t.ID)
	if err != nil {
		return out, err
	}
	switch {
	case len(execs) > crystallize.MaxCalls:
		out.Problem = fmt.Sprintf("the trace has more than %d calls", crystallize.MaxCalls)
		return out, nil
	case len(execs) < t.Calls:
		out.Problem = "executions of the trace were removed by retention"
		return out, nil
	}
	for _, id := range execs {
		c, err := h.loadCall(ctx, tenant, id, creds)
		if errors.Is(err, testrun.ErrNotRecordable) {
			out.Problem = err.Error()
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out.Calls = append(out.Calls, c)
	}
	return out, nil
}

func (h *handlers) loadCall(ctx context.Context, tenant, id uuid.UUID, creds map[string]string) (crystallize.Call, error) {
	ex, err := h.store.Execution(ctx, tenant, id)
	if err != nil {
		return crystallize.Call{}, err
	}
	def, err := h.store.LoadDefinition(ctx, tenant, ex.WorkflowID, ex.VersionID)
	if err != nil {
		return crystallize.Call{}, err
	}
	deploy.Portable(def, deploy.Refs{Credentials: creds}) // credentials by name
	i := slices.IndexFunc(def.Nodes, func(n workflow.Node) bool { return n.ID == actionNodeID })
	if i < 0 {
		return crystallize.Call{}, fmt.Errorf("execution %s is not an agent action", id)
	}
	n := def.Nodes[i]
	c := crystallize.Call{ExecutionID: id, Status: ex.Status, Type: n.Type, Params: n.Params, Credentials: map[string]string{}}
	for slot, ref := range n.Credentials {
		c.Credentials[slot] = ref.Name
		if ref.Name == "" {
			return c, fmt.Errorf("%w: a credential it used was deleted", testrun.ErrNotRecordable)
		}
	}
	ref, err := workflow.ParseTypeRef(n.Type)
	if err != nil {
		return c, err
	}
	node, ok := h.registry.Node(ref)
	if !ok {
		return c, fmt.Errorf("%w: this server does not know %s", testrun.ErrNotRecordable, n.Type)
	}
	c.SideEffects = testrun.HasSideEffects(node.Describe())
	if ex.Status == "cancelled" { // left out like a failed call
		return c, nil
	}
	runs, err := testrun.LoadRuns(ctx, h.store, tenant, ex)
	if err != nil {
		return c, err
	}
	for _, run := range runs {
		switch run.NodeID {
		case actionTriggerID:
			c.Input = run.Outputs[workflow.PortMain]
		case actionNodeID:
			c.Outputs, c.Binary, c.Error = run.Outputs, run.Binary, run.Error
		}
	}
	return c, nil
}
