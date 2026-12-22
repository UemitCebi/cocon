package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/testrun"
	"cocon.xebi.io/internal/trigger"
	"cocon.xebi.io/internal/workflow"
)

// Workflow is a workflow with its draft.
type Workflow struct {
	ID        uuid.UUID `json:"id"`
	ProjectID uuid.UUID `json:"projectId"`
	// Key identifies a workflow deployed from files (ADR 0027).
	Key                *string `json:"key"`
	Name               string  `json:"name"`
	PublishedVersionID *string `json:"publishedVersionId"`
	// Active workflows fire their triggers (ADR 0023).
	Active         bool            `json:"active"`
	DraftRevision  int             `json:"draftRevision"`
	DraftUpdatedAt *time.Time      `json:"draftUpdatedAt,omitempty"`
	Draft          json.RawMessage `json:"draft,omitempty"`
	// Issues are the validation findings of the draft (errors block publish
	// and draft runs; warnings do not).
	Issues workflow.Issues `json:"issues,omitempty"`
	// Task is the agent task the published version does (ADR 0045).
	Task *string `json:"task,omitempty"`
	// Regression is set while the published version is flagged as regressed.
	Regression *Regression `json:"regression,omitempty"`
	CreatedAt  time.Time   `json:"createdAt"`
	UpdatedAt  time.Time   `json:"updatedAt"`
}

// Regression is the flag of a workflow whose runs fail (ADR 0045 step 4).
type Regression struct {
	Since time.Time `json:"since"`
	// ExecutionID is the failed run that set the flag.
	ExecutionID uuid.UUID `json:"executionId"`
	// Failures is how many runs in a row had failed then.
	Failures int `json:"failures"`
}

// Version is a stored workflow version.
type Version struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	ParentID   *string         `json:"parentId,omitempty"`
	AuthorID   *uuid.UUID      `json:"authorId,omitempty"`
	Message    string          `json:"message,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
	Definition json.RawMessage `json:"definition,omitempty"`
}

// Publication is one move of the published pointer.
type Publication struct {
	VersionID string     `json:"versionId"`
	Action    string     `json:"action"`
	ActorID   *uuid.UUID `json:"actorId,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
}

// invalidWorkflow is a definition that does not compile (422 with issues).
type invalidWorkflow struct{ issues workflow.Issues }

func (e *invalidWorkflow) Error() string { return "the workflow has validation errors" }

// parseDefinition reads a definition from a request field.
func parseDefinition(raw json.RawMessage) (*workflow.Definition, error) {
	if len(raw) == 0 {
		return nil, &badRequest{msg: "definition is required"}
	}
	def, err := workflow.Parse(raw)
	if err != nil {
		return nil, &badRequest{msg: err.Error()}
	}
	return def, nil
}

// issuesOf compiles def and returns all findings.
func (h *handlers) issuesOf(def *workflow.Definition) workflow.Issues {
	_, triggerIssues := trigger.Collect(def)
	triggerIssues = append(triggerIssues, testrun.RejectPinned(def)...)
	g, err := graph.Compile(def, h.registry)
	var ve *workflow.ValidationError
	switch {
	case errors.As(err, &ve):
		return append(ve.Issues, triggerIssues...)
	case err != nil:
		return append(workflow.Issues{{Severity: workflow.SeverityError, Code: workflow.CodeInvalidValue, Path: "", Message: err.Error()}}, triggerIssues...)
	}
	return append(g.Warnings, triggerIssues...)
}

func (h *handlers) toWorkflow(w sqlcgen.Workflow, withDraft bool) Workflow {
	out := Workflow{ID: w.ID, ProjectID: w.ProjectID, Name: w.Name, Active: w.Active, DraftRevision: int(w.DraftRevision),
		CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt}
	if w.PublishedVersionID.Valid {
		out.PublishedVersionID = &w.PublishedVersionID.String
	}
	if w.Key.Valid {
		out.Key = &w.Key.String
	}
	if w.Task.Valid {
		out.Task = &w.Task.String
	}
	if w.RegressedAt.Valid {
		out.Regression = &Regression{Since: w.RegressedAt.Time, ExecutionID: w.RegressedExecutionID.Bytes, Failures: int(w.RegressedFailures)}
	}
	if w.DraftUpdatedAt.Valid {
		out.DraftUpdatedAt = &w.DraftUpdatedAt.Time
	}
	if withDraft && len(w.Draft) > 0 {
		out.Draft = w.Draft
		if def, err := store.DraftDefinition(w); err == nil {
			out.Issues = h.issuesOf(def)
		}
	}
	return out
}

// workflowFor loads a workflow and checks perm in its project.
func (h *handlers) workflowFor(r *http.Request, p auth.Principal, perm auth.Permission) (sqlcgen.Workflow, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return sqlcgen.Workflow{}, err
	}
	w, err := h.store.Workflow(r.Context(), p.TenantID, id)
	if err != nil {
		return sqlcgen.Workflow{}, err
	}
	if _, err := h.auth.Authorize(r.Context(), p, w.ProjectID, perm); err != nil {
		return sqlcgen.Workflow{}, err
	}
	if !p.MayUseWorkflow(w.ID) {
		return sqlcgen.Workflow{}, store.ErrNotFound
	}
	return w, nil
}

func (h *handlers) listWorkflows(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	if err == nil {
		_, err = h.auth.Authorize(r.Context(), p, project, auth.WorkflowRead)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	rows, err := h.store.Workflows(r.Context(), p.TenantID, project)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := make([]Workflow, 0, len(rows))
	for _, row := range rows {
		if !p.MayUseWorkflow(row.ID) {
			continue
		}
		out = append(out, h.toWorkflow(sqlcgen.Workflow{ID: row.ID, ProjectID: row.ProjectID, Name: row.Name, PublishedVersionID: row.PublishedVersionID, Active: row.Active,
			DraftRevision: row.DraftRevision, DraftUpdatedAt: row.DraftUpdatedAt, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt, Key: row.Key, Task: row.Task,
			RegressedAt: row.RegressedAt, RegressedExecutionID: row.RegressedExecutionID, RegressedFailures: row.RegressedFailures}, false))
	}
	writeJSON(w, http.StatusOK, items(out))
}

func (h *handlers) createWorkflow(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	if err == nil {
		_, err = h.auth.Authorize(r.Context(), p, project, auth.WorkflowWrite)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in struct {
		Definition json.RawMessage `json:"definition"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	def, err := parseDefinition(in.Definition)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	row, err := h.store.CreateWorkflowDraft(r.Context(), p.TenantID, project, def, p.UserID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, h.toWorkflow(row, true))
}

func (h *handlers) getWorkflow(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowRead)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, h.toWorkflow(row, true))
}

func (h *handlers) saveDraft(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowWrite)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in struct {
		Definition   json.RawMessage `json:"definition"`
		BaseRevision *int            `json:"baseRevision"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	if in.BaseRevision == nil {
		h.fail(w, r, &badRequest{msg: "baseRevision is required (the draftRevision the change is based on)"})
		return
	}
	def, err := parseDefinition(in.Definition)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if _, err := h.store.SaveDraft(r.Context(), p.TenantID, row.ID, def, *in.BaseRevision, p.UserID); err != nil {
		h.fail(w, r, err)
		return
	}
	row, err = h.store.Workflow(r.Context(), p.TenantID, row.ID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, h.toWorkflow(row, true))
}

// compiledDraft parses and compiles the draft; invalid drafts are 422.
func (h *handlers) compiledDraft(row sqlcgen.Workflow) (*workflow.Definition, error) {
	if len(row.Draft) == 0 {
		return nil, &badRequest{msg: "the workflow has no draft"}
	}
	def, err := store.DraftDefinition(row)
	if err != nil {
		return nil, &badRequest{msg: err.Error()}
	}
	if issues := h.issuesOf(def); issues.HasErrors() {
		return nil, &invalidWorkflow{issues: issues}
	}
	return def, nil
}

func (h *handlers) publish(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	// Agent tokens never hold workflow:publish; an author token may request
	// a publish when an approval policy allows it (ADR 0031).
	perm := auth.WorkflowPublish
	if p.IsAgent() {
		perm = auth.WorkflowWrite
	}
	row, err := h.workflowFor(r, p, perm)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in struct {
		Message      string `json:"message,omitempty"`
		BaseRevision *int   `json:"baseRevision,omitempty"`
		// Fixtures are run against the draft and shown to the approver.
		Fixtures []TestFixture `json:"fixtures,omitempty"`
	}
	if err := decodeLimit(r, &in, maxDeployBody); err != nil {
		h.fail(w, r, err)
		return
	}
	fixtures := in.Fixtures
	in.Fixtures = nil // not stored with the request: they hold real data
	if err := checkEvidence(p, row, fixtures); err != nil {
		h.fail(w, r, err)
		return
	}
	if in.BaseRevision != nil && *in.BaseRevision != int(row.DraftRevision) {
		h.fail(w, r, store.ErrRevisionConflict)
		return
	}
	def, err := h.compiledDraft(row)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if p.IsAgent() {
		published := ""
		if row.PublishedVersionID.Valid {
			published = row.PublishedVersionID.String
		}
		if h.gate(w, r, p, gateSpec{project: row.ProjectID, action: store.ApprovalPublish, workflow: &row.ID, required: true,
			pin: fmt.Sprintf("revision %d of %s", row.DraftRevision, published), request: in,
			summarize: func() (any, error) {
				sum := map[string]any{"workflowId": row.ID, "key": row.Key.String, "name": row.Name, "draftRevision": row.DraftRevision,
					"publishedVersionId": published, "message": in.Message}
				ev, err := h.evidence(r.Context(), p, row, def, fixtures)
				if ev != nil {
					sum["evidence"] = ev
				}
				return sum, err
			}}) {
			return
		}
	}
	regs, _ := trigger.Collect(def) // errors were reported by compiledDraft
	version, changed, err := h.store.Publish(r.Context(), p.TenantID, row.ID, int(row.DraftRevision), def, in.Message, p.UserID, regs)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	status := http.StatusOK
	if changed {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{"versionId": version, "changed": changed})
}

func (h *handlers) rollback(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowPublish)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in struct {
		VersionID string `json:"versionId"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	regs, err := h.regsOf(r.Context(), p.TenantID, row.ID, in.VersionID)
	if errors.Is(err, store.ErrNotFound) {
		err = store.ErrNotPublished
	}
	if err == nil {
		err = h.store.Rollback(r.Context(), p.TenantID, row.ID, in.VersionID, p.UserID, regs)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"versionId": in.VersionID})
}

// clearRegression removes the regression flag without a new version, e.g.
// after an outage of a system the workflow uses. Agent tokens never hold
// workflow:publish, so a person decides.
func (h *handlers) clearRegression(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowPublish)
	if err == nil {
		_, err = h.store.ClearRegression(r.Context(), p.TenantID, row.ID)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) listVersions(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowRead)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	rows, err := h.store.Versions(r.Context(), p.TenantID, row.ID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := make([]Version, len(rows))
	for i, v := range rows {
		out[i] = Version{ID: v.ID, Kind: v.Kind, Message: v.Message.String, CreatedAt: v.CreatedAt}
		if v.ParentID.Valid {
			out[i].ParentID = &v.ParentID.String
		}
		if v.AuthorID.Valid {
			id := uuid.UUID(v.AuthorID.Bytes)
			out[i].AuthorID = &id
		}
	}
	writeJSON(w, http.StatusOK, items(out))
}

// listSchemas returns the newest inferred output schema per node and port
// (ENGINE.md §6.5). ?version= narrows it to a version ID or "published".
func (h *handlers) listSchemas(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowRead)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	version := r.URL.Query().Get("version")
	if version == "published" {
		if !row.PublishedVersionID.Valid {
			writeJSON(w, http.StatusOK, items([]store.PortSchema{}))
			return
		}
		version = row.PublishedVersionID.String
	}
	out, err := h.store.LatestSchemas(r.Context(), p.TenantID, row.ID, version)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items(out))
}

func (h *handlers) getVersion(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowRead)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v, err := h.store.Version(r.Context(), p.TenantID, row.ID, r.PathValue("versionId"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := Version{ID: v.ID, Kind: v.Kind, Message: v.Message.String, CreatedAt: v.CreatedAt, Definition: v.Definition}
	if v.ParentID.Valid {
		out.ParentID = &v.ParentID.String
	}
	if v.AuthorID.Valid {
		id := uuid.UUID(v.AuthorID.Bytes)
		out.AuthorID = &id
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *handlers) listPublications(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowRead)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	rows, err := h.store.Publications(r.Context(), p.TenantID, row.ID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := make([]Publication, len(rows))
	for i, pub := range rows {
		out[i] = Publication{VersionID: pub.VersionID, Action: pub.Action, CreatedAt: pub.CreatedAt}
		if pub.ActorID.Valid {
			id := uuid.UUID(pub.ActorID.Bytes)
			out[i].ActorID = &id
		}
	}
	writeJSON(w, http.StatusOK, items(out))
}

// startExecution runs the published version (default), the draft (saved as
// a draft snapshot) or a given version.
func (h *handlers) startExecution(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowRun)
	if err == nil && !p.MayInvoke(row.ID) {
		err = auth.ErrForbidden
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in struct {
		Version       string          `json:"version,omitempty"`
		Input         json.RawMessage `json:"input,omitempty"`
		TriggerNodeID string          `json:"triggerNodeId,omitempty"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	ctx := r.Context()
	version := in.Version
	if p.IsAgent() && version != "" && version != "published" {
		h.fail(w, r, &forbidden{msg: "agent tokens run published versions only; test drafts with fixtures (ADR 0029)"})
		return
	}
	switch version {
	case "", "published":
		if !row.PublishedVersionID.Valid {
			h.fail(w, r, &badRequest{msg: `the workflow is not published; run with "version": "draft"`})
			return
		}
		version = row.PublishedVersionID.String
	case "draft":
		def, err := h.compiledDraft(row)
		if err == nil {
			version, err = h.store.SaveVersionAs(ctx, p.TenantID, row.ID, def, store.VersionDraftSnapshot,
				row.PublishedVersionID.String, "", p.UserID)
		}
		if err != nil {
			h.fail(w, r, err)
			return
		}
	default:
		if _, err := h.store.Version(ctx, p.TenantID, row.ID, version); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	if h.gate(w, r, p, gateSpec{project: row.ProjectID, action: store.ApprovalRun, workflow: &row.ID, pin: version, request: in,
		summary: map[string]any{"workflowId": row.ID, "key": row.Key.String, "name": row.Name, "versionId": version,
			"triggerNodeId": in.TriggerNodeID, "inputBytes": len(in.Input)}}) {
		return
	}
	id, err := h.engine.Start(ctx, runner.StartRequest{TenantID: p.TenantID, WorkflowID: row.ID, VersionID: version,
		TriggerNodeID: in.TriggerNodeID, Input: in.Input})
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Location", "/v1/executions/"+id.String())
	writeJSON(w, http.StatusAccepted, map[string]any{"executionId": id, "versionId": version})
}

func queryInt(r *http.Request, name string, def, lo, hi int) (int, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		return 0, &badRequest{msg: name + " must be an integer between " + strconv.Itoa(lo) + " and " + strconv.Itoa(hi)}
	}
	return n, nil
}
