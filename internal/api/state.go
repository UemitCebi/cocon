package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/pkg/sdk"
)

// workflowState is the API form of a workflow's state (ADR 0032).
type workflowState struct {
	State       json.RawMessage `json:"state"`
	Version     int64           `json:"version"`
	UpdatedAt   *time.Time      `json:"updatedAt,omitempty"`
	ExecutionID *uuid.UUID      `json:"executionId,omitempty"`
	UpdatedBy   *uuid.UUID      `json:"updatedBy,omitempty"`
}

func toWorkflowState(ws store.WorkflowState) workflowState {
	out := workflowState{State: ws.State, Version: ws.Version, ExecutionID: ws.ExecutionID, UpdatedBy: ws.UpdatedBy}
	if !ws.UpdatedAt.IsZero() {
		out.UpdatedAt = &ws.UpdatedAt
	}
	return out
}

func (h *handlers) getWorkflowState(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowRead)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ws, err := h.store.WorkflowState(r.Context(), p.TenantID, row.ID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toWorkflowState(ws))
}

// putWorkflowState replaces the state, for example to reset a watermark.
// It changes what a published workflow does, so it needs workflow:publish
// (people only).
func (h *handlers) putWorkflowState(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowPublish)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in struct {
		State json.RawMessage `json:"state"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	var state map[string]any
	if len(in.State) == 0 || sdk.DecodeJSON(in.State, &state) != nil || state == nil {
		h.fail(w, r, &badRequest{msg: "state must be an object"})
		return
	}
	ws, err := h.store.PutWorkflowState(r.Context(), p.TenantID, row.ID, p.UserID, state)
	if err != nil {
		if store.IsStateInvalid(err) {
			err = &badRequest{msg: err.Error()}
		}
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toWorkflowState(ws))
}
