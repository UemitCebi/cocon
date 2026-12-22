package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/audit"
	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/workflow"
)

// Approval policies (ADR 0031): a gated agent request is stored instead of
// run; a person approves or rejects it; an approved request is replayed
// in-process as the agent token, through the same handler and checks.

// errApprovalStale refuses a replay whose request no longer matches what
// was approved.
var errApprovalStale = errors.New("what was approved changed in the meantime (draft, published version or deploy plan); nothing was done, the agent must request again")

// replayKey marks the in-process replay of an approved request. Context
// values cannot come from a client, so only replay() sets it.
type replayKey struct{}

type replayCall struct {
	approval  store.Approval
	principal auth.Principal
}

func replayOf(ctx context.Context) (*replayCall, bool) {
	rc, ok := ctx.Value(replayKey{}).(*replayCall)
	return rc, ok
}

// gateSpec describes an agent request that passed every other check.
type gateSpec struct {
	project uuid.UUID
	action  string
	// workflow is the workflow the request acts on (publish, run).
	workflow *uuid.UUID
	// covered decides whether a policy applies; nil: it covers workflow.
	covered func(store.ApprovalPolicy) bool
	// required: without a covering policy the request is refused, because
	// agents may do it only with approval (publish).
	required bool
	// pin is what the request was checked against; a replay must match it.
	pin string
	// request is the decoded input, replayed on approval.
	request any
	// summary shows an approver what the request does; summarize makes it
	// instead when that is work only a request that waits needs.
	summary   any
	summarize func() (any, error)
}

// gate applies the approval policies to an agent's request. It reports
// whether it answered the request: as an approval request, or with an
// error. People's requests and matching replays pass.
func (h *handlers) gate(w http.ResponseWriter, r *http.Request, p auth.Principal, g gateSpec) bool {
	if !p.IsAgent() {
		return false
	}
	ctx := r.Context()
	if rc, ok := replayOf(ctx); ok {
		a := rc.approval
		if a.Action != g.action || a.Pin != g.pin || (g.workflow != nil && (a.WorkflowID == nil || *a.WorkflowID != *g.workflow)) {
			writeJSON(w, http.StatusConflict, apiError{Code: "approval_stale", Message: errApprovalStale.Error()})
			return true
		}
		return false
	}
	pol, ok, err := h.store.ApprovalPolicyFor(ctx, p.TenantID, g.project, g.action)
	if err != nil {
		h.fail(w, r, err)
		return true
	}
	covers := g.covered
	if covers == nil {
		covers = func(pol store.ApprovalPolicy) bool { return g.workflow == nil || pol.Covers(*g.workflow) }
	}
	if !ok || !covers(pol) {
		if g.required {
			h.fail(w, r, &forbidden{msg: "agent tokens cannot " + g.action + " this workflow: a person does it, or a project admin sets a " +
				g.action + " approval policy so that agents can request it (ADR 0031)"})
			return true
		}
		return false
	}
	req, err := json.Marshal(g.request)
	if err == nil && len(req) > maxBody {
		err = &badRequest{msg: "the request is too large to wait for approval"}
	}
	if err == nil && g.summarize != nil {
		g.summary, err = g.summarize()
	}
	var sum []byte
	if err == nil {
		sum, err = json.Marshal(g.summary)
	}
	if err != nil {
		h.fail(w, r, err)
		return true
	}
	a, err := h.store.CreateApproval(ctx, store.NewApproval{TenantID: p.TenantID, ProjectID: g.project, Action: g.action,
		WorkflowID: g.workflow, TokenID: p.TokenID, UserID: p.UserID, Method: r.Method, Path: r.URL.Path, Request: req,
		Pin: g.pin, Summary: sum, ExpiresAt: time.Now().Add(time.Duration(pol.ExpiresAfter))})
	if err != nil {
		h.fail(w, r, err)
		return true
	}
	h.notifyApproval(ctx, p.TenantID, pol, a)
	w.Header().Set("Location", "/v1/approvals/"+a.ID.String())
	a.Request = nil
	writeJSON(w, http.StatusAccepted, map[string]any{"approval": a,
		"message": "an approval policy requires a person to approve this " + g.action + "; nothing happens until then. " +
			"Follow it at /v1/approvals/" + a.ID.String() + " (MCP: get_approval). It expires at " + a.ExpiresAt.UTC().Format(time.RFC3339) + "."})
	return true
}

// notifyApproval starts the policy's notification workflow with the
// approval (without the stored request). Best effort: the approval request
// stands even if the workflow cannot start.
func (h *handlers) notifyApproval(ctx context.Context, tenant uuid.UUID, pol store.ApprovalPolicy, a store.Approval) {
	if pol.NotifyWorkflowID == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	wf, err := h.store.Workflow(ctx, tenant, *pol.NotifyWorkflowID)
	if err == nil && (wf.ProjectID != a.ProjectID || !wf.PublishedVersionID.Valid) {
		err = errors.New("the notification workflow is not a published workflow of the project")
	}
	var input []byte
	if err == nil {
		a.Request = nil
		input, err = json.Marshal(map[string]any{"approval": a, "approvePath": "/v1/approvals/" + a.ID.String() + "/approve",
			"rejectPath": "/v1/approvals/" + a.ID.String() + "/reject"})
	}
	if err == nil {
		_, err = h.engine.Start(ctx, runner.StartRequest{TenantID: tenant, WorkflowID: wf.ID, VersionID: wf.PublishedVersionID.String,
			Input: input, Mode: "approval"})
	}
	if err != nil {
		h.log.WarnContext(ctx, "approval notification workflow not started", "approval", a.ID, "workflow", *pol.NotifyWorkflowID, "err", err)
	}
}

// maxReplayResult bounds the answer of a replay that an approval keeps.
const maxReplayResult = 64 << 10

// replay runs an approved request in-process as its agent token, as the
// token is now, and returns the answer.
func (h *handlers) replay(ctx context.Context, tenant uuid.UUID, a store.Approval) (int, json.RawMessage) {
	ctx = context.WithoutCancel(ctx)
	p, err := h.auth.TokenPrincipal(ctx, tenant, a.TokenID)
	if err != nil {
		code, msg := "token_unusable", "the agent token is revoked or expired, or its user is disabled; nothing was done"
		if !errors.Is(err, auth.ErrUnauthenticated) {
			h.log.ErrorContext(ctx, "approval replay: token lookup failed", "approval", a.ID, "err", err)
			code, msg = "internal", "internal error; nothing was done"
		}
		b, _ := json.Marshal(apiError{Code: code, Message: msg})
		return http.StatusForbidden, b
	}
	if ev := audit.EventFrom(ctx); ev != nil {
		ctx = audit.WithParentVia(ctx, ev.ID, audit.ViaApproval)
	}
	ctx = context.WithValue(ctx, replayKey{}, &replayCall{approval: a, principal: p})
	req, err := http.NewRequestWithContext(ctx, a.Method, a.Path, bytes.NewReader(a.Request))
	if err != nil {
		b, _ := json.Marshal(apiError{Code: "internal", Message: "internal error; nothing was done"})
		return http.StatusInternalServerError, b
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	body := rec.Body.Bytes()
	if len(body) > maxReplayResult || !json.Valid(body) {
		body, _ = json.Marshal(map[string]any{"truncated": true, "bytes": len(body)})
	}
	return rec.Code, body
}

// decideApproval approves or rejects an approval (project:manage, people
// only). An approved request is replayed at once.
func (h *handlers) decideApproval(approve bool) func(http.ResponseWriter, *http.Request, auth.Principal) {
	return func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
		if p.IsAgent() {
			h.fail(w, r, &forbidden{msg: "agent tokens cannot decide approvals; a person does (ADR 0031)"})
			return
		}
		id, err := pathID(r, "id")
		var a store.Approval
		if err == nil {
			a, err = h.store.Approval(r.Context(), p.TenantID, id)
		}
		if err == nil {
			_, err = h.auth.Authorize(r.Context(), p, a.ProjectID, auth.ProjectManage)
		}
		var in struct {
			Comment string `json:"comment"`
		}
		if err == nil {
			err = decodeOptional(r, &in)
		}
		if err == nil && len(in.Comment) > 1000 {
			err = &badRequest{msg: "comment exceeds 1000 characters"}
		}
		if err == nil {
			a, err = h.store.DecideApproval(r.Context(), p.TenantID, id, approve, p.UserID, in.Comment)
		}
		if errors.Is(err, store.ErrApprovalClosed) {
			writeJSON(w, http.StatusConflict, apiError{Code: "approval_closed", Message: "the approval is no longer pending (decided or expired)"})
			return
		}
		if err != nil {
			h.fail(w, r, err)
			return
		}
		if approve {
			status, result := h.replay(r.Context(), p.TenantID, a)
			if err := h.store.SetApprovalResult(context.WithoutCancel(r.Context()), p.TenantID, id, status < 400, status, result); err != nil {
				h.log.ErrorContext(r.Context(), "approval result not stored", "approval", id, "err", err)
			}
		}
		out, err := h.store.Approval(r.Context(), p.TenantID, id)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// getApproval returns an approval: to project admins, and to the agent
// token that requested it.
func (h *handlers) getApproval(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	id, err := pathID(r, "id")
	var a store.Approval
	if err == nil {
		a, err = h.store.Approval(r.Context(), p.TenantID, id)
	}
	if err == nil {
		err = h.mayReadApprovals(r, p, a.ProjectID)
	}
	if err == nil && p.IsAgent() && a.TokenID != p.TokenID {
		err = store.ErrNotFound
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

func (h *handlers) mayReadApprovals(r *http.Request, p auth.Principal, project uuid.UUID) error {
	perm := auth.ProjectManage
	if p.IsAgent() {
		perm = auth.ProjectRead // agents see their own approvals only
	}
	_, err := h.auth.Authorize(r.Context(), p, project, perm)
	return err
}

// listApprovals lists a project's approvals, newest first; agent tokens
// see their own.
func (h *handlers) listApprovals(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	if err == nil {
		err = h.mayReadApprovals(r, p, project)
	}
	f := store.ApprovalFilter{Status: r.URL.Query().Get("status")}
	if err == nil {
		f.Limit, err = queryInt(r, "limit", 50, 1, 200)
	}
	if err == nil && f.Status != "" && !validApprovalStatus(f.Status) {
		err = &badRequest{msg: "status must be pending, approved, failed, rejected or expired"}
	}
	if err == nil {
		if c := r.URL.Query().Get("cursor"); c != "" {
			id, perr := uuid.Parse(c)
			if perr != nil {
				err = &badRequest{msg: "cursor must be a UUID"}
			}
			f.Before = &id
		}
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if p.IsAgent() {
		f.TokenID = &p.TokenID
	}
	limit := f.Limit
	f.Limit++
	items, err := h.store.Approvals(r.Context(), p.TenantID, project, f)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var next *string
	if len(items) > limit {
		items = items[:limit]
		c := items[limit-1].ID.String()
		next = &c
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next})
}

func validApprovalStatus(s string) bool {
	switch s {
	case store.ApprovalPending, store.ApprovalApproved, store.ApprovalFailed, store.ApprovalRejected, store.ApprovalExpired:
		return true
	}
	return false
}

func validApprovalAction(s string) bool {
	return s == store.ApprovalPublish || s == store.ApprovalRun || s == store.ApprovalDeploy || s == store.ApprovalAct
}

// listApprovalPolicies lists a project's policies to anyone who can read
// the project, agents included: they can tell which actions will wait.
func (h *handlers) listApprovalPolicies(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	if err == nil {
		_, err = h.auth.Authorize(r.Context(), p, project, auth.ProjectRead)
	}
	var items []store.ApprovalPolicy
	if err == nil {
		items, err = h.store.ApprovalPolicies(r.Context(), p.TenantID, project)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// Bounds of a policy's expiresAfter.
const (
	minApprovalExpiry     = time.Minute
	maxApprovalExpiry     = 30 * 24 * time.Hour
	defaultApprovalExpiry = 24 * time.Hour
)

// setApprovalPolicy creates or replaces a policy (project:manage).
func (h *handlers) setApprovalPolicy(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, action, err := h.policyTarget(r, p)
	var in struct {
		Workflows        []uuid.UUID `json:"workflows"`
		NodeTypes        []string    `json:"nodeTypes"`
		ExpiresAfter     string      `json:"expiresAfter"`
		NotifyWorkflowID *uuid.UUID  `json:"notifyWorkflowId"`
	}
	if err == nil {
		err = decodeOptional(r, &in)
	}
	pol := store.ApprovalPolicy{Action: action, Workflows: in.Workflows, NotifyWorkflowID: in.NotifyWorkflowID,
		ExpiresAfter: store.Duration(defaultApprovalExpiry)}
	if err == nil && in.ExpiresAfter != "" {
		d, perr := time.ParseDuration(in.ExpiresAfter)
		if perr != nil || d < minApprovalExpiry || d > maxApprovalExpiry || d%time.Second != 0 {
			err = &badRequest{msg: "expiresAfter must be a duration in whole seconds from 1m to 720h"}
		}
		pol.ExpiresAfter = store.Duration(d)
	}
	if err == nil && len(in.Workflows) > 1000 {
		err = &badRequest{msg: "at most 1000 workflows"}
	}
	if err == nil {
		pol.NodeTypes, err = policyNodeTypes(action, in.Workflows, in.NodeTypes)
	}
	ids := in.Workflows
	if in.NotifyWorkflowID != nil {
		ids = append(append([]uuid.UUID{}, ids...), *in.NotifyWorkflowID)
	}
	if err == nil {
		var ok bool
		if ok, err = h.store.ProjectHasWorkflows(r.Context(), p.TenantID, project, ids); err == nil && !ok {
			err = &badRequest{msg: "workflows and notifyWorkflowId must be workflows of the project"}
		}
	}
	if err == nil {
		pol, err = h.store.SetApprovalPolicy(r.Context(), p.TenantID, project, pol, p.UserID)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, pol)
}

// policyNodeTypes checks the node types of a policy: only act policies
// have them (and no workflows); sorted, without duplicates.
func policyNodeTypes(action string, workflows []uuid.UUID, types []string) ([]string, error) {
	if action != store.ApprovalAct {
		if len(types) > 0 {
			return nil, &badRequest{msg: "nodeTypes limit act policies only"}
		}
		return nil, nil
	}
	if len(workflows) > 0 {
		return nil, &badRequest{msg: "act policies cover agent actions, not workflows; limit them with nodeTypes"}
	}
	if len(types) > 100 {
		return nil, &badRequest{msg: "at most 100 nodeTypes"}
	}
	for _, t := range types {
		if _, err := workflow.ParseTypeRef(t); err != nil {
			return nil, &badRequest{msg: "nodeTypes: " + err.Error()}
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(types))), nil
}

func (h *handlers) deleteApprovalPolicy(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, action, err := h.policyTarget(r, p)
	if err == nil {
		err = h.store.DeleteApprovalPolicy(r.Context(), p.TenantID, project, action)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) policyTarget(r *http.Request, p auth.Principal) (uuid.UUID, string, error) {
	project, err := pathID(r, "id")
	if err != nil {
		return uuid.Nil, "", err
	}
	if _, err := h.auth.Authorize(r.Context(), p, project, auth.ProjectManage); err != nil {
		return uuid.Nil, "", err
	}
	action := r.PathValue("action")
	if !validApprovalAction(action) {
		return uuid.Nil, "", &badRequest{msg: "action must be publish, run, deploy or act"}
	}
	return project, action, nil
}

// decodeOptional is decode for bodies that may be empty.
func decodeOptional(r *http.Request, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return &badRequest{msg: "invalid body: " + err.Error()}
	}
	if len(raw) > maxBody {
		return &badRequest{msg: "body too large"}
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return decode(r, dst)
}
