package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/deploy"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/workflow"
)

// Agent actions (ADR 0045, step 1): an agent runs one node it chooses with
// project credentials by name. Each call is an execution of mode "agent"
// of the project's hidden action workflow, so retries, timeouts, netguard,
// redaction, binary data and audit apply as for any execution. Calls are
// grouped into traces by an agent-given task.

// ActionMode is the execution mode of agent actions.
const ActionMode = "agent"

// The node IDs of an action's workflow.
const (
	actionTriggerID = "input"
	actionNodeID    = "action"
)

// refusedActionTypes are node types that make no sense as a single step:
// they wait, call other workflows, answer webhooks, or keep workflow state,
// which the shared action workflow would mix across tasks.
var refusedActionTypes = map[string]bool{
	"core.wait": true, "core.approval": true, "core.executeWorkflow": true, "core.respondToWebhook": true,
	"core.setState": true, "core.dedupe": true,
}

// ActionRequest runs one node (POST /v1/projects/{id}/actions).
type ActionRequest struct {
	Type   string         `json:"type"`
	Params map[string]any `json:"params,omitempty"`
	// Credentials map the node's credential slots to credential names.
	Credentials map[string]string `json:"credentials,omitempty"`
	// Input are the node's input items: an object or an array of objects.
	Input json.RawMessage `json:"input,omitempty"`
	// Task names what the agent is doing ("refund-order"); TraceID
	// continues an attempt, without it a new trace starts.
	Task    string     `json:"task"`
	TraceID *uuid.UUID `json:"traceId,omitempty"`
}

// ActionStarted is the answer to an action: the execution runs.
type ActionStarted struct {
	ExecutionID uuid.UUID `json:"executionId"`
	TraceID     uuid.UUID `json:"traceId"`
	NodeID      string    `json:"nodeId"`
	VersionID   string    `json:"versionId"`
	// Workflow is the published workflow that does the task, if there is one.
	Workflow *TaskWorkflow `json:"workflow,omitempty"`
}

// TaskWorkflow is the published workflow linked to an agent task (ADR 0045
// step 3).
type TaskWorkflow struct {
	ID   uuid.UUID `json:"id"`
	Key  *string   `json:"key"`
	Name string    `json:"name"`
	// Regressed: its runs fail; keep doing the task step by step (step 4).
	Regressed bool `json:"regressed"`
}

// taskWorkflow looks up the published workflow of a task. It is a hint, so
// a failure is only logged.
func (h *handlers) taskWorkflow(ctx context.Context, tenant, project uuid.UUID, task string) *TaskWorkflow {
	wf, ok, err := h.store.TaskWorkflow(ctx, tenant, project, task)
	if err != nil {
		h.log.WarnContext(ctx, "looking up the workflow of a task failed", "task", task, "err", err)
	}
	if err != nil || !ok {
		return nil
	}
	out := &TaskWorkflow{ID: wf.ID, Name: wf.Name, Regressed: wf.RegressedAt.Valid}
	if wf.Key.Valid {
		out.Key = &wf.Key.String
	}
	return out
}

// mayAct checks that the caller may run agent actions in a project: agent
// tokens need act, people workflow:run; credentials need credential:use.
func (h *handlers) mayAct(r *http.Request, p auth.Principal, project uuid.UUID, credentials bool) error {
	perm := auth.WorkflowRun
	if p.IsAgent() {
		if !p.Scope.Has(auth.CapAct) {
			return &forbidden{msg: "agent actions need the act capability"}
		}
		perm = auth.ProjectRead
	}
	if _, err := h.auth.Authorize(r.Context(), p, project, perm); err != nil {
		return err
	}
	if credentials {
		_, err := h.auth.Authorize(r.Context(), p, project, auth.CredentialUse)
		return err
	}
	return nil
}

// runAction starts one node as an agent action.
func (h *handlers) runAction(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	var req ActionRequest
	if err == nil {
		err = decodeLimit(r, &req, maxDeployBody)
	}
	if err == nil {
		err = h.mayAct(r, p, project, len(req.Credentials) > 0)
	}
	if err == nil {
		err = h.checkAction(p, req)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ctx := r.Context()
	def, err := h.actionDefinition(r, p, project, req)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	pin, err := def.VersionID()
	if err != nil {
		h.fail(w, r, err)
		return
	}
	// The pin covers the node, its params and the resolved credentials; the
	// replay of an approved action must build the same definition. Without
	// traceId the replay starts the trace, whose ID the approval's result
	// holds.
	if h.gate(w, r, p, gateSpec{project: project, action: store.ApprovalAct, pin: pin, request: req,
		covered: func(pol store.ApprovalPolicy) bool { return pol.CoversType(req.Type) },
		summary: map[string]any{"type": req.Type, "task": req.Task, "traceId": req.TraceID, "params": req.Params,
			"credentials": req.Credentials, "inputBytes": len(req.Input)}}) {
		return
	}
	wf, err := h.store.ActionWorkflow(ctx, p.TenantID, project)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	version, err := h.store.SaveVersionAs(ctx, p.TenantID, wf, def, store.VersionDraftSnapshot, "", "agent action: "+req.Task, p.UserID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	trace := &store.TraceCall{New: req.TraceID == nil, ProjectID: project, Task: req.Task, TokenID: p.TokenID, UserID: p.UserID}
	if trace.New {
		trace.ID = uuid.Must(uuid.NewV7())
	} else {
		trace.ID = *req.TraceID
	}
	id, err := h.engine.Start(ctx, runner.StartRequest{TenantID: p.TenantID, WorkflowID: wf, VersionID: version,
		TriggerNodeID: actionTriggerID, Input: req.Input, Mode: ActionMode, Trace: trace})
	if errors.Is(err, store.ErrTraceClosed) {
		writeJSON(w, http.StatusConflict, apiError{Code: "trace_closed",
			Message: "the trace is not open: it ended, had no call for 24 hours, or belongs to another token or task; leave traceId out to start a new one"})
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Location", "/v1/executions/"+id.String())
	writeJSON(w, http.StatusAccepted, ActionStarted{ExecutionID: id, TraceID: trace.ID, NodeID: actionNodeID, VersionID: version,
		Workflow: h.taskWorkflow(ctx, p.TenantID, project, req.Task)})
}

// checkAction checks the request before anything is resolved: the task,
// the node type, and the token's act lists.
func (h *handlers) checkAction(p auth.Principal, req ActionRequest) error {
	if !workflow.ValidTask(req.Task) {
		return &badRequest{msg: `task names what you are doing, e.g. "refund-order": 1 to 100 of a-z, 0-9, ".", "_", "-", "/"`}
	}
	ref, err := workflow.ParseTypeRef(req.Type)
	if err != nil {
		return &badRequest{msg: err.Error()}
	}
	ti, ok := h.registry.Lookup(ref)
	switch {
	case !ok:
		return &badRequest{msg: "unknown node type " + req.Type + "; describe_node_types lists them"}
	case ti.Kind != workflow.KindAction || refusedActionTypes[ref.Name]:
		return &badRequest{msg: req.Type + " cannot run as an action: triggers, loops, waits, approvals, sub-workflows, webhook answers and workflow state need a workflow"}
	}
	names := slices.Sorted(maps.Values(req.Credentials))
	if !p.MayActWith(req.Type, names) {
		return &forbidden{msg: "this token may not run " + req.Type + " with these credentials; its act lists (actTypes, actCredentials) must name both"}
	}
	return nil
}

// actionDefinition builds the action's workflow: a manual trigger with the
// input items, connected to the node; credentials are resolved by name.
func (h *handlers) actionDefinition(r *http.Request, p auth.Principal, project uuid.UUID, req ActionRequest) (*workflow.Definition, error) {
	node := workflow.Node{ID: actionNodeID, Type: req.Type, Name: req.Type, Params: req.Params}
	if len(req.Credentials) > 0 {
		creds, err := h.vault.List(r.Context(), p.TenantID, project)
		if err != nil {
			return nil, err
		}
		refs := deploy.Refs{Credentials: map[string]string{}, Workflows: map[string]string{}}
		for _, c := range creds {
			refs.Credentials[c.Name] = c.ID.String()
		}
		node.Credentials = map[string]workflow.CredentialRef{}
		for slot, name := range req.Credentials {
			node.Credentials[slot] = workflow.CredentialRef{Name: name}
		}
		def := &workflow.Definition{Nodes: []workflow.Node{node}}
		if issues := deploy.Resolve(def, refs); issues.HasErrors() {
			return nil, &invalidWorkflow{issues: issues}
		}
		node = def.Nodes[0]
	}
	def := &workflow.Definition{SchemaVersion: workflow.SchemaVersion, Name: "agent action",
		Nodes:       []workflow.Node{{ID: actionTriggerID, Type: "core.manualTrigger@1", Name: "input"}, node},
		Connections: []workflow.Connection{{From: actionTriggerID, FromPort: workflow.PortMain, To: actionNodeID, ToPort: workflow.PortMain}}}
	if issues := h.issuesOf(def); issues.HasErrors() {
		return nil, &invalidWorkflow{issues: issues}
	}
	return def, nil
}

// EndTraceRequest closes a trace (POST /v1/projects/{id}/traces/{traceId}/end).
type EndTraceRequest struct {
	Outcome string  `json:"outcome"`
	Note    *string `json:"note,omitempty"`
}

// endTrace closes an open trace of the caller's token with an outcome.
// Only succeeded traces are evidence for crystallization (ADR 0045).
func (h *handlers) endTrace(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	var trace uuid.UUID
	if err == nil {
		trace, err = pathID(r, "traceId")
	}
	var req EndTraceRequest
	if err == nil {
		err = decode(r, &req)
	}
	if err == nil {
		err = h.mayAct(r, p, project, false)
	}
	switch {
	case err != nil:
	case req.Outcome != store.TraceSucceeded && req.Outcome != store.TraceFailed:
		err = &badRequest{msg: `outcome is "succeeded" or "failed"`}
	case req.Note != nil && len(*req.Note) > 2000:
		err = &badRequest{msg: "note: at most 2000 characters"}
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	t, err := h.store.EndTrace(r.Context(), p.TenantID, project, p.TokenID, trace, req.Outcome, req.Note)
	if errors.Is(err, store.ErrTraceClosed) {
		writeJSON(w, http.StatusConflict, apiError{Code: "trace_closed",
			Message: "the trace is not open: it ended already, was abandoned after 24 hours without a call, or belongs to another token"})
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// TraceView is a trace with its executions in call order.
type TraceView struct {
	store.Trace
	Executions []uuid.UUID `json:"executions"`
}

// getTrace returns a trace (GET /v1/traces/{id}); it needs execution:read
// in the trace's project.
func (h *handlers) getTrace(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	id, err := pathID(r, "id")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	t, execs, err := h.store.Trace(r.Context(), p.TenantID, id)
	if err == nil {
		_, err = h.auth.Authorize(r.Context(), p, t.ProjectID, auth.ExecutionRead)
	}
	if err == nil && p.LimitedToWorkflows() && !p.Scope.Has(auth.CapAct) {
		err = store.ErrNotFound
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, TraceView{Trace: t, Executions: execs})
}
