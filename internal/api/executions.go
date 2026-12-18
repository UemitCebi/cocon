package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/pkg/sdk"
)

// Execution is an execution with its node runs.
type Execution struct {
	ID         uuid.UUID  `json:"id"`
	WorkflowID uuid.UUID  `json:"workflowId"`
	VersionID  string     `json:"versionId"`
	Mode       string     `json:"mode"`
	Status     string     `json:"status"`
	RetryOf    *uuid.UUID `json:"retryOf,omitempty"`
	// ParentExecutionID is the execution whose Execute Sub-Workflow node
	// waits for this one (ADR 0024).
	ParentExecutionID *uuid.UUID             `json:"parentExecutionId,omitempty"`
	Error             json.RawMessage        `json:"error,omitempty"`
	CreatedAt         time.Time              `json:"createdAt"`
	FinishedAt        *time.Time             `json:"finishedAt,omitempty"`
	NodeRuns          []store.NodeRunSummary `json:"nodeRuns,omitempty"`
	// DataPrunedAt is when saveData or the tenant's retention removed the
	// item payloads (ADR 0024).
	DataPrunedAt *time.Time `json:"dataPrunedAt,omitempty"`
	// ErrorWorkflow is set on failed executions whose workflow names an
	// error workflow (detail only).
	ErrorWorkflow *ErrorWorkflowRun `json:"errorWorkflow,omitempty"`
	// StateAfter is the workflow state this execution saved (ADR 0032).
	StateAfter json.RawMessage `json:"stateAfter,omitempty"`
}

// ErrorWorkflowRun says whether a failed execution's error workflow was started.
type ErrorWorkflowRun struct {
	WorkflowID  uuid.UUID  `json:"workflowId"`
	Status      string     `json:"status"` // pending | started | failed
	ExecutionID *uuid.UUID `json:"executionId,omitempty"`
	Failure     string     `json:"failure,omitempty"`
}

// NodeRun is the detail of one node run.
type NodeRun struct {
	store.NodeRunSummary
	Attempts json.RawMessage             `json:"attempts"`
	Inputs   []store.InputRef            `json:"inputs"`
	Outputs  map[string][]map[string]any `json:"outputs"`
	Schemas  map[string]json.RawMessage  `json:"schemas"`
	// Pruned: the outputs were removed by the retention policy.
	Pruned bool `json:"pruned,omitempty"`
	// Binary lists the binary data references per port and item index
	// (only items that have some); download with GET .../blobs/{blobId}.
	Binary map[string]map[int]map[string]sdk.BlobRef `json:"binary,omitempty"`
}

var executionStatuses = []string{"running", "waiting", "succeeded", "failed", "cancelled"}

// executionFor loads an execution and checks perm in its workflow's project.
func (h *handlers) executionFor(r *http.Request, p auth.Principal, perm auth.Permission) (sqlcgen.Execution, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return sqlcgen.Execution{}, err
	}
	ex, err := h.store.Execution(r.Context(), p.TenantID, id)
	if err != nil {
		return sqlcgen.Execution{}, err
	}
	wf, err := h.store.Workflow(r.Context(), p.TenantID, ex.WorkflowID)
	if err != nil {
		return sqlcgen.Execution{}, err
	}
	if _, err := h.auth.Authorize(r.Context(), p, wf.ProjectID, perm); err != nil {
		return sqlcgen.Execution{}, err
	}
	// An act token reads its actions even with an invoke list (ADR 0045).
	action := wf.TestOf.String == store.ActionWorkflowKey && p.IsAgent() && p.Scope.Has(auth.CapAct)
	if !p.MayUseWorkflow(wf.ID) && !action {
		return sqlcgen.Execution{}, store.ErrNotFound
	}
	return ex, nil
}

func toExecution(e sqlcgen.Execution) Execution {
	out := Execution{ID: e.ID, WorkflowID: e.WorkflowID, VersionID: e.VersionID, Mode: e.Mode, Status: e.Status,
		Error: e.Error, CreatedAt: e.CreatedAt, StateAfter: e.StateAfter}
	if e.RetryOf.Valid {
		id := uuid.UUID(e.RetryOf.Bytes)
		out.RetryOf = &id
	}
	if e.FinishedAt.Valid {
		out.FinishedAt = &e.FinishedAt.Time
	}
	if e.DataPrunedAt.Valid {
		out.DataPrunedAt = &e.DataPrunedAt.Time
	}
	if e.ParentExecutionID.Valid {
		id := uuid.UUID(e.ParentExecutionID.Bytes)
		out.ParentExecutionID = &id
	}
	return out
}

func (h *handlers) listExecutions(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.ExecutionRead)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	q := r.URL.Query()
	status := q.Get("status")
	if status != "" && !slices.Contains(executionStatuses, status) {
		h.fail(w, r, &badRequest{msg: "status must be one of running, succeeded, failed, cancelled"})
		return
	}
	limit, err := queryInt(r, "limit", 50, 1, 200)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var before uuid.UUID
	if c := q.Get("cursor"); c != "" {
		if before, err = uuid.Parse(c); err != nil {
			h.fail(w, r, &badRequest{msg: "invalid cursor"})
			return
		}
	}
	rows, err := h.store.Executions(r.Context(), p.TenantID, store.ExecutionFilter{WorkflowID: row.ID, Status: status, Before: before, Limit: limit + 1})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var next *string
	if len(rows) > limit {
		rows = rows[:limit]
		c := rows[limit-1].ID.String()
		next = &c
	}
	out := make([]Execution, len(rows))
	for i, e := range rows {
		out[i] = toExecution(sqlcgen.Execution{ID: e.ID, WorkflowID: e.WorkflowID, VersionID: e.VersionID, Mode: e.Mode,
			Status: e.Status, RetryOf: e.RetryOf, Error: e.Error, CreatedAt: e.CreatedAt, FinishedAt: e.FinishedAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out, "nextCursor": next})
}

func (h *handlers) getExecution(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	ex, err := h.executionFor(r, p, auth.ExecutionRead)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	runs, err := h.store.NodeRuns(r.Context(), p.TenantID, ex.ID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := toExecution(ex)
	out.NodeRuns = runs
	if ex.Status == "failed" {
		t, err := h.store.ErrorTriggerOf(r.Context(), p.TenantID, ex.ID)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		if t != nil {
			ew := &ErrorWorkflowRun{WorkflowID: t.WorkflowID, ExecutionID: t.ErrorExecutionID, Failure: t.Failure, Status: "started"}
			switch {
			case t.Pending:
				ew.Status = "pending"
			case t.ErrorExecutionID == nil:
				ew.Status = "failed"
			}
			out.ErrorWorkflow = ew
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *handlers) getNodeRun(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	ex, err := h.executionFor(r, p, auth.ExecutionRead)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	nodeID, scope := r.PathValue("nodeId"), r.URL.Query().Get("scope")
	runs, err := h.store.NodeRuns(r.Context(), p.TenantID, ex.ID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	i := slices.IndexFunc(runs, func(s store.NodeRunSummary) bool { return s.NodeID == nodeID && s.Scope == scope })
	if i < 0 {
		h.fail(w, r, store.ErrNotFound)
		return
	}
	nr, err := h.store.NodeRunByKey(r.Context(), p.TenantID, ex.ID, nodeID, scope)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := NodeRun{NodeRunSummary: runs[i], Attempts: nr.AttemptsLog, Inputs: []store.InputRef{}, Outputs: map[string][]map[string]any{}}
	if len(nr.Inputs) > 0 {
		if err := json.Unmarshal(nr.Inputs, &out.Inputs); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	if out.Schemas, err = h.store.OutputSchemas(r.Context(), p.TenantID, ex.ID, nodeID, scope); err != nil {
		h.fail(w, r, err)
		return
	}
	out.Pruned = ex.DataPrunedAt.Valid
	for port, n := range runs[i].ItemCounts {
		if n == 0 || out.Pruned {
			continue
		}
		raw, err := h.store.LoadOutputItems(r.Context(), p.TenantID, ex.ID, store.InputRef{FromNode: nodeID, FromScope: scope, FromPort: port})
		if err != nil {
			h.fail(w, r, err)
			return
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var its []struct {
			JSON   map[string]any         `json:"json"`
			Binary map[string]sdk.BlobRef `json:"binary"`
		}
		if err := dec.Decode(&its); err != nil {
			h.fail(w, r, err)
			return
		}
		objs := make([]map[string]any, len(its))
		for k, it := range its {
			objs[k] = it.JSON
			if len(it.Binary) > 0 {
				if out.Binary == nil {
					out.Binary = map[string]map[int]map[string]sdk.BlobRef{}
				}
				if out.Binary[port] == nil {
					out.Binary[port] = map[int]map[string]sdk.BlobRef{}
				}
				out.Binary[port][k] = it.Binary
			}
		}
		out.Outputs[port] = objs
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *handlers) cancelExecution(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	ex, err := h.executionFor(r, p, auth.ExecutionCancel)
	if err == nil {
		err = h.engine.Cancel(r.Context(), p.TenantID, ex.ID)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (h *handlers) retryExecution(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	ex, err := h.executionFor(r, p, auth.ExecutionRetry)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in struct {
		FromNodeID string `json:"fromNodeId"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	if in.FromNodeID == "" {
		h.fail(w, r, &badRequest{msg: "fromNodeId is required"})
		return
	}
	id, err := h.engine.Retry(r.Context(), p.TenantID, ex.ID, in.FromNodeID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Location", "/v1/executions/"+id.String())
	writeJSON(w, http.StatusAccepted, map[string]any{"executionId": id, "versionId": ex.VersionID, "retryOf": ex.ID})
}

// resumeExecution wakes a resumable wait (Wait in mode resume, Approval)
// for an authenticated caller with execution:resume.
func (h *handlers) resumeExecution(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	ex, err := h.executionFor(r, p, auth.ExecutionResume)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in struct {
		NodeID string          `json:"nodeId"`
		Data   json.RawMessage `json:"data"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	node, err := h.store.Resume(r.Context(), store.ResumeRequest{TenantID: p.TenantID, ExecutionID: ex.ID, NodeID: in.NodeID,
		Data: in.Data, By: p.UserID.String()})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"executionId": ex.ID, "nodeId": node})
}

// resumeByURL serves the public resume URL /v1/resume/{id}/{token}/{nodeId}:
// the token is the capability. POST passes its JSON body as data, GET its
// query parameters (for links in emails and chat messages).
func (h *handlers) resumeByURL(w http.ResponseWriter, r *http.Request) {
	notFound := func() {
		writeJSON(w, http.StatusNotFound, apiError{Code: "not_found", Message: "nothing to resume at this URL"})
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		notFound()
		return
	}
	tenant, err := h.store.ResumeTenant(r.Context(), id, r.PathValue("token"))
	if errors.Is(err, store.ErrNotFound) {
		notFound()
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var data json.RawMessage
	if r.Method == http.MethodPost {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.webhooks.MaxBody))
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge):
			writeJSON(w, http.StatusRequestEntityTooLarge, apiError{Code: "too_large", Message: "the request body is too large"})
			return
		case err != nil:
			writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid", Message: "cannot read the request body"})
			return
		case len(bytes.TrimSpace(body)) > 0 && !json.Valid(body):
			writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid", Message: "the body must be JSON"})
			return
		}
		data = body
	} else {
		q := map[string]any{}
		for k, v := range r.URL.Query() {
			q[k] = queryValue(v[len(v)-1])
		}
		data, _ = json.Marshal(q) // strings and booleans: cannot fail
	}
	node, err := h.store.Resume(r.Context(), store.ResumeRequest{TenantID: tenant, ExecutionID: id, NodeID: r.PathValue("nodeId"),
		Data: data, By: "resumeUrl"})
	if errors.Is(err, store.ErrNotWaiting) {
		writeJSON(w, http.StatusConflict, apiError{Code: "not_waiting", Message: "the node is not waiting (any more)"})
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"executionId": id, "nodeId": node})
}

// queryValue turns "true"/"false" into booleans, so ?approved=true works as
// an approval link.
func queryValue(s string) any {
	switch s {
	case "true":
		return true
	case "false":
		return false
	}
	return s
}

// getBlob downloads binary data that the execution's items reference. It is
// always sent as an attachment with nosniff and a sandbox CSP, so uploaded
// HTML or SVG never runs in the API's origin.
func (h *handlers) getBlob(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	ex, err := h.executionFor(r, p, auth.ExecutionRead)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	rc, info, err := h.store.ExecutionBlob(r.Context(), p.TenantID, ex.ID, r.PathValue("blobId"))
	if errors.Is(err, store.ErrNoBlobStore) {
		err = store.ErrNotFound
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	defer func() { _ = rc.Close() }()
	ct := info.MimeType
	if ct == "" {
		ct = "application/octet-stream"
	}
	hd := w.Header()
	hd.Set("Content-Type", ct)
	hd.Set("Content-Length", strconv.FormatInt(info.Size, 10))
	hd.Set("Content-Disposition", "attachment")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Security-Policy", "sandbox")
	hd.Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}
