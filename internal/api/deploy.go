package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/deploy"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/trigger"
)

// maxDeployBody bounds deploy requests (many workflows at once).
const maxDeployBody = 16 << 20

// deploy plans and applies a deploy of workflows from files (ADR 0027).
// dryRun only plans. Invalid workflows are 422 with the plan.
func (h *handlers) deploy(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	var req deploy.Request
	if err == nil {
		err = decodeLimit(r, &req, maxDeployBody)
	}
	if err == nil {
		_, err = h.auth.Authorize(r.Context(), p, project, auth.WorkflowWrite)
	}
	if err == nil && req.NeedsPublish() {
		_, err = h.auth.Authorize(r.Context(), p, project, auth.WorkflowPublish)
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
	plan, err := deploy.MakePlan(req, current, creds, h.issuesOf)
	if errors.Is(err, deploy.ErrBadRequest) {
		h.fail(w, r, &badRequest{msg: err.Error()})
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !plan.Valid {
		writeJSON(w, http.StatusUnprocessableEntity, struct {
			apiError
			Plan *deploy.Plan `json:"plan"`
		}{apiError{Code: "invalid_workflow", Message: "some workflows have validation errors"}, plan})
		return
	}
	if req.DryRun || !plan.Changes() {
		writeJSON(w, http.StatusOK, plan)
		return
	}
	// An agent's change to existing workflows may need approval (ADR 0031);
	// creating workflows does not.
	if h.gate(w, r, p, gateSpec{project: project, action: store.ApprovalDeploy, pin: planPin(plan), request: req, summary: plan,
		covered: func(pol store.ApprovalPolicy) bool {
			for _, e := range plan.Entries {
				if e.Draft == deploy.Update && pol.Covers(e.WorkflowID) {
					return true
				}
			}
			return false
		}}) {
		return
	}
	steps := make([]store.DeployStep, len(plan.Entries))
	for i, e := range plan.Entries {
		st := store.DeployStep{Entry: e}
		if active, ok := req.Activation[e.Key]; ok {
			st.Active = &active
		}
		if st.Regs, err = h.liveRegs(r, p, e, st.Active); err != nil {
			h.fail(w, r, err)
			return
		}
		steps[i] = st
	}
	if err := h.store.ApplyDeploy(r.Context(), p.TenantID, project, steps, req.Message, p.UserID); err != nil {
		h.fail(w, r, err)
		return
	}
	plan.Applied = true
	writeJSON(w, http.StatusOK, plan)
}

// liveRegs returns the trigger registrations of the version that is live
// after a deploy step, when the store needs them: the workflow is or
// becomes active.
func (h *handlers) liveRegs(r *http.Request, p auth.Principal, e deploy.Entry, active *bool) (trigger.Set, error) {
	willBeActive := e.WasActive
	if active != nil {
		willBeActive = *active
	}
	if !willBeActive {
		return trigger.Set{}, nil
	}
	if e.Publish == deploy.Publish {
		regs, _ := trigger.Collect(e.Def) // errors were reported by the plan
		return regs, nil
	}
	return h.regsOf(r.Context(), p.TenantID, e.WorkflowID, e.WasPublished)
}

// ExportedWorkflow is a workflow's draft in source form.
type ExportedWorkflow struct {
	WorkflowID uuid.UUID `json:"workflowId"`
	Key        *string   `json:"key"`
	// SuggestedKey is a free key derived from the name, for workflows
	// without one.
	SuggestedKey string          `json:"suggestedKey,omitempty"`
	Definition   json.RawMessage `json:"definition"`
}

// export returns the project's drafts in source form: credentials by name,
// workflow references by key where the project knows them (ADR 0027).
func (h *handlers) export(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	if err == nil {
		_, err = h.auth.Authorize(r.Context(), p, project, auth.WorkflowRead)
	}
	if err == nil && p.LimitedToWorkflows() {
		err = auth.ErrForbidden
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
	refs := deploy.Refs{Credentials: creds, Workflows: map[string]string{}}
	taken := map[string]bool{}
	for _, c := range current {
		if c.Key != "" {
			refs.Workflows[c.Key] = c.ID.String()
			taken[c.Key] = true
		}
	}
	out := []ExportedWorkflow{}
	for _, c := range current {
		if c.Draft == nil {
			continue
		}
		deploy.Portable(c.Draft, refs)
		def, err := c.Draft.Canonical()
		if err != nil {
			h.fail(w, r, err)
			return
		}
		e := ExportedWorkflow{WorkflowID: c.ID, Definition: def}
		if c.Key != "" {
			e.Key = &c.Key
		} else {
			e.SuggestedKey = freeKey(deploy.SuggestKey(c.Name), taken)
		}
		out = append(out, e)
	}
	writeJSON(w, http.StatusOK, items(out))
}

// freeKey returns key, or key-2, key-3, … if taken, and marks it taken.
func freeKey(key string, taken map[string]bool) string {
	k := key
	for n := 2; taken[k]; n++ {
		k = key + "-" + strconv.Itoa(n)
	}
	taken[k] = true
	return k
}

// setWorkflowKey sets or clears (null) a workflow's key.
func (h *handlers) setWorkflowKey(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowWrite)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in struct {
		Key *string `json:"key"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	key := ""
	if in.Key != nil {
		key = *in.Key
		if !deploy.ValidKey(key) {
			h.fail(w, r, &badRequest{msg: "invalid key: lower-case segments of letters, digits and dashes separated by /, at most 200 characters"})
			return
		}
	}
	if err := h.store.SetWorkflowKey(r.Context(), p.TenantID, row.ID, key); err != nil {
		h.fail(w, r, err)
		return
	}
	row, err = h.store.Workflow(r.Context(), p.TenantID, row.ID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, h.toWorkflow(row, false))
}

// planPin fingerprints a deploy plan by what each step was planned
// against, so that an approved deploy is applied only to the same state.
func planPin(plan *deploy.Plan) string {
	h := sha256.New()
	for _, e := range plan.Entries {
		fmt.Fprintf(h, "%s|%s|%s|%d|%s|%s|%s\n", e.Key, e.WorkflowID, e.Draft, e.BaseRevision, e.WasPublished, e.VersionID, e.Publish)
	}
	return hex.EncodeToString(h.Sum(nil))
}
