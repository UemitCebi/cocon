package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/testrun"
	"cocon.xebi.io/internal/workflow"
)

// maxBody bounds request bodies of the JSON endpoints.
const maxBody = 1 << 20

type handlers struct {
	auth     *auth.Service
	log      *slog.Logger
	store    *store.Store
	engine   *runner.Engine
	vault    *credential.Vault
	registry *registry.Registry
	events   *store.ExecutionEvents // nil: waiting webhook requests poll
	webhooks WebhookConfig
	limiter  *rateLimiter
	// mux serves the routes; approved agent requests are replayed through
	// it (ADR 0031).
	mux http.Handler
}

type route struct {
	method, path string
	handler      http.Handler
}

// routes lists every /v1 route behind authentication; the contract test
// compares it with api/openapi.yaml.
func (h *handlers) routes() []route {
	return []route{
		{"POST", "/v1/auth/login", http.HandlerFunc(h.login)},
		{"POST", "/v1/auth/logout", h.authed(h.logout)},
		{"GET", "/v1/me", h.authed(h.me)},
		{"GET", "/v1/tenant", h.authed(h.getTenant)},
		{"PATCH", "/v1/tenant", h.authed(h.updateTenant)},
		{"PUT", "/v1/me/password", h.authed(h.changePassword)},
		{"GET", "/v1/me/tokens", h.authed(h.listTokens)},
		{"POST", "/v1/me/tokens", h.authed(h.createToken)},
		{"DELETE", "/v1/me/tokens/{id}", h.authed(h.revokeToken)},
		{"GET", "/v1/users", h.authed(h.listUsers)},
		{"POST", "/v1/users", h.authed(h.createUser)},
		{"PATCH", "/v1/users/{id}", h.authed(h.updateUser)},
		{"GET", "/v1/projects", h.authed(h.listProjects)},
		{"POST", "/v1/projects", h.authed(h.createProject)},
		{"PATCH", "/v1/projects/{id}", h.authed(h.updateProject)},
		{"GET", "/v1/projects/{id}/members", h.authed(h.listMembers)},
		{"GET", "/v1/projects/{id}/audit", h.authed(h.listProjectAudit)},
		{"GET", "/v1/audit", h.authed(h.listTenantAudit)},
		{"POST", "/v1/projects/{id}/agent-tokens", h.authed(h.createAgentToken)},
		{"GET", "/v1/projects/{id}/approval-policies", h.authed(h.listApprovalPolicies)},
		{"PUT", "/v1/projects/{id}/approval-policies/{action}", h.authed(h.setApprovalPolicy)},
		{"DELETE", "/v1/projects/{id}/approval-policies/{action}", h.authed(h.deleteApprovalPolicy)},
		{"GET", "/v1/projects/{id}/approvals", h.authed(h.listApprovals)},
		{"GET", "/v1/approvals/{id}", h.authed(h.getApproval)},
		{"POST", "/v1/approvals/{id}/approve", h.authed(h.decideApproval(true))},
		{"POST", "/v1/approvals/{id}/reject", h.authed(h.decideApproval(false))},
		{"GET", "/v1/projects/{id}/agent-tokens", h.authed(h.listAgentTokens)},
		{"DELETE", "/v1/projects/{id}/agent-tokens/{tokenId}", h.authed(h.revokeAgentToken)},
		{"PUT", "/v1/projects/{id}/members/{userId}", h.authed(h.setMember)},
		{"DELETE", "/v1/projects/{id}/members/{userId}", h.authed(h.removeMember)},
		{"GET", "/v1/projects/{id}/workflows", h.authed(h.listWorkflows)},
		{"POST", "/v1/projects/{id}/workflows", h.authed(h.createWorkflow)},
		{"POST", "/v1/projects/{id}/deploy", h.authed(h.deploy)},
		{"GET", "/v1/projects/{id}/export", h.authed(h.export)},
		{"POST", "/v1/projects/{id}/tests", h.authed(h.runTests)},
		{"GET", "/v1/executions/{id}/fixture", h.authed(h.recordFixture)},
		{"POST", "/v1/projects/{id}/actions", h.authed(h.runAction)},
		{"POST", "/v1/projects/{id}/traces/{traceId}/end", h.authed(h.endTrace)},
		{"POST", "/v1/projects/{id}/proposals", h.authed(h.proposeWorkflow)},
		{"GET", "/v1/traces/{id}", h.authed(h.getTrace)},
		{"GET", "/v1/workflows/{id}", h.authed(h.getWorkflow)},
		{"PUT", "/v1/workflows/{id}/key", h.authed(h.setWorkflowKey)},
		{"PUT", "/v1/workflows/{id}/draft", h.authed(h.saveDraft)},
		{"POST", "/v1/workflows/{id}/publish", h.authed(h.publish)},
		{"POST", "/v1/workflows/{id}/rollback", h.authed(h.rollback)},
		{"DELETE", "/v1/workflows/{id}/regression", h.authed(h.clearRegression)},
		{"GET", "/v1/workflows/{id}/versions", h.authed(h.listVersions)},
		{"GET", "/v1/workflows/{id}/schemas", h.authed(h.listSchemas)},
		{"GET", "/v1/workflows/{id}/state", h.authed(h.getWorkflowState)},
		{"PUT", "/v1/workflows/{id}/state", h.authed(h.putWorkflowState)},
		{"GET", "/v1/workflows/{id}/versions/{versionId}", h.authed(h.getVersion)},
		{"GET", "/v1/workflows/{id}/publications", h.authed(h.listPublications)},
		{"POST", "/v1/workflows/{id}/executions", h.authed(h.startExecution)},
		{"GET", "/v1/workflows/{id}/executions", h.authed(h.listExecutions)},
		{"GET", "/v1/executions/{id}", h.authed(h.getExecution)},
		{"GET", "/v1/executions/{id}/node-runs/{nodeId}", h.authed(h.getNodeRun)},
		{"GET", "/v1/executions/{id}/blobs/{blobId}", h.authed(h.getBlob)},
		{"POST", "/v1/executions/{id}/cancel", h.authed(h.cancelExecution)},
		{"POST", "/v1/executions/{id}/retry", h.authed(h.retryExecution)},
		{"POST", "/v1/executions/{id}/resume", h.authed(h.resumeExecution)},
		{"GET", "/v1/resume/{id}/{token}/{nodeId}", http.HandlerFunc(h.resumeByURL)},
		{"POST", "/v1/resume/{id}/{token}/{nodeId}", http.HandlerFunc(h.resumeByURL)},
		{"GET", "/v1/projects/{id}/credentials", h.authed(h.listCredentials)},
		{"POST", "/v1/projects/{id}/credentials", h.authed(h.createCredential)},
		{"PATCH", "/v1/credentials/{id}", h.authed(h.updateCredential)},
		{"DELETE", "/v1/credentials/{id}", h.authed(h.deleteCredential)},
		{"GET", "/v1/oauth2/callback", http.HandlerFunc(h.oauthCallback)},
		{"GET", "/v1/oauth2/{id}", h.authed(h.oauth)},
		{"POST", "/v1/oauth2/{id}/start", h.authed(h.oauth)},
		{"POST", "/v1/oauth2/{id}/finish", h.authed(h.oauth)},
		{"GET", "/v1/credential-types", h.authed(h.listCredentialTypes)},
		{"GET", "/v1/node-types", h.authed(h.listNodeTypes)},
		{"POST", "/v1/workflows/{id}/activate", h.authed(h.activate)},
		{"POST", "/v1/workflows/{id}/deactivate", h.authed(h.deactivate)},
		{"GET", "/v1/workflows/{id}/triggers", h.authed(h.listTriggers)},
		{"", "/v1/hooks/{tenant}/{path...}", http.HandlerFunc(h.hook)},
	}
}

type principalKey struct{}

// authed resolves the bearer token and passes the principal on.
func (h *handlers) authed(next func(http.ResponseWriter, *http.Request, auth.Principal)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p auth.Principal
		if rc, ok := replayOf(r.Context()); ok {
			p = rc.principal // an approved request, replayed as its agent token
		} else {
			secret, ok := bearer(r)
			if !ok {
				h.fail(w, r, auth.ErrUnauthenticated)
				return
			}
			var err error
			if p, err = h.auth.Authenticate(r.Context(), secret); err != nil {
				h.fail(w, r, err)
				return
			}
		}
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
		if auditable(p, r) {
			h.audited(w, r, p, next)
			return
		}
		next(w, r, p)
	})
}

func bearer(r *http.Request) (string, bool) {
	v := r.Header.Get("Authorization")
	scheme, token, ok := strings.Cut(v, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	return strings.TrimSpace(token), true
}

// apiError is the error body of every /v1 endpoint.
type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (h *handlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	var inv *auth.InvalidError
	var bad *badRequest
	var forb *forbidden
	var invWf *invalidWorkflow
	var ve *workflow.ValidationError
	status, code, msg := http.StatusInternalServerError, "internal", "internal error"
	switch {
	case errors.Is(err, auth.ErrUnauthenticated):
		w.Header().Set("WWW-Authenticate", `Bearer realm="cocon"`)
		status, code, msg = http.StatusUnauthorized, "unauthenticated", err.Error()
	case errors.Is(err, auth.ErrInvalidLogin):
		status, code, msg = http.StatusUnauthorized, "invalid_login", err.Error()
	case errors.Is(err, auth.ErrRateLimited):
		w.Header().Set("Retry-After", "900")
		status, code, msg = http.StatusTooManyRequests, "rate_limited", err.Error()
	case errors.Is(err, auth.ErrForbidden):
		status, code, msg = http.StatusForbidden, "forbidden", err.Error()
	case errors.Is(err, auth.ErrNotFound):
		status, code, msg = http.StatusNotFound, "not_found", err.Error()
	case errors.Is(err, auth.ErrConflict):
		status, code, msg = http.StatusConflict, "conflict", err.Error()
	case errors.Is(err, store.ErrNotFound), errors.Is(err, credential.ErrNotFound):
		status, code, msg = http.StatusNotFound, "not_found", "not found"
	case errors.Is(err, store.ErrDeployConflict):
		status, code, msg = http.StatusConflict, "deploy_conflict", "the project changed since the deploy was planned; plan and deploy again"
	case errors.Is(err, store.ErrKeyTaken):
		status, code, msg = http.StatusConflict, "conflict", "another workflow of the project has this key"
	case errors.Is(err, store.ErrRevisionConflict):
		status, code, msg = http.StatusConflict, "revision_conflict", "the draft was changed in the meantime; reload it and apply your change again"
	case errors.Is(err, credential.ErrNameTaken):
		status, code, msg = http.StatusConflict, "conflict", err.Error()
	case errors.Is(err, store.ErrExecutionRunning):
		status, code, msg = http.StatusConflict, "execution_running", "the execution is still running; cancel it or wait until it has finished"
	case errors.Is(err, store.ErrTriggerConflict):
		status, code, msg = http.StatusConflict, "trigger_conflict", err.Error()
	case errors.Is(err, store.ErrNotPublishedYet):
		status, code, msg = http.StatusConflict, "not_published", "publish the workflow before activating it"
	case errors.Is(err, store.ErrNotWaiting):
		status, code, msg = http.StatusConflict, "not_waiting", "no resumable node run is waiting (for this node)"
	case errors.Is(err, store.ErrAmbiguousResume):
		status, code, msg = http.StatusBadRequest, "invalid", err.Error()
	case errors.Is(err, testrun.ErrNotRecordable):
		status, code, msg = http.StatusConflict, "not_recordable", err.Error()
	case errors.Is(err, store.ErrDataPruned):
		status, code, msg = http.StatusConflict, "data_pruned", "the execution's data was removed by its retention policy; start a new execution instead"
	case errors.Is(err, store.ErrExecutionFinished):
		status, code, msg = http.StatusConflict, "execution_finished", "the execution is not running"
	case errors.Is(err, store.ErrNotPublished), errors.Is(err, runner.ErrInvalidInput), errors.Is(err, runner.ErrTrigger), errors.Is(err, runner.ErrRetryNode),
		errors.Is(err, credential.ErrUnknownType), errors.Is(err, credential.ErrInvalidData):
		status, code, msg = http.StatusBadRequest, "invalid", err.Error()
	case errors.Is(err, credential.ErrNoMasterKey):
		status, code, msg = http.StatusServiceUnavailable, "credentials_unavailable", "credentials are not configured on this server (COCON_MASTER_KEY)"
	case errors.As(err, &invWf):
		writeJSON(w, http.StatusUnprocessableEntity, struct {
			apiError
			Issues workflow.Issues `json:"issues"`
		}{apiError{Code: "invalid_workflow", Message: invWf.Error()}, invWf.issues})
		return
	case errors.As(err, &ve):
		writeJSON(w, http.StatusUnprocessableEntity, struct {
			apiError
			Issues workflow.Issues `json:"issues"`
		}{apiError{Code: "invalid_workflow", Message: "the workflow has validation errors"}, ve.Issues})
		return
	case errors.As(err, &inv):
		status, code, msg = http.StatusBadRequest, "invalid", inv.Msg
	case errors.As(err, &bad):
		status, code, msg = http.StatusBadRequest, "invalid", bad.msg
	case errors.As(err, &forb):
		status, code, msg = http.StatusForbidden, "forbidden", forb.msg
	default:
		h.log.ErrorContext(r.Context(), "request failed", "path", r.URL.Path, "err", err)
	}
	writeJSON(w, status, apiError{Code: code, Message: msg})
}

// forbidden is a 403 with a specific message.
type forbidden struct{ msg string }

func (e *forbidden) Error() string { return e.msg }

type badRequest struct{ msg string }

func (e *badRequest) Error() string { return e.msg }

// decode reads a strict JSON body (unknown fields rejected, 1 MiB at most).
func decode(r *http.Request, dst any) error { return decodeLimit(r, dst, maxBody) }

// decodeLimit is decode with another size limit.
func decodeLimit(r *http.Request, dst any, limit int64) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return &badRequest{msg: "invalid JSON body: " + err.Error()}
	}
	if dec.More() {
		return &badRequest{msg: "invalid JSON body: trailing data"}
	}
	return nil
}

func pathID(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		return uuid.Nil, auth.ErrNotFound
	}
	return id, nil
}

type list[T any] struct {
	Items []T `json:"items"`
}

func items[T any](xs []T) list[T] {
	if xs == nil {
		xs = []T{}
	}
	return list[T]{Items: xs}
}

// --- auth and the caller ---------------------------------------------------------

func (h *handlers) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Tenant   string `json:"tenant"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	secret, expires, err := h.auth.Login(r.Context(), in.Tenant, in.Email, in.Password)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"token": secret, "expiresAt": expires.UTC()})
}

func (h *handlers) logout(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if err := h.auth.Logout(r.Context(), p); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) me(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	u, err := h.auth.Me(r.Context(), p)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (h *handlers) changePassword(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var in struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.auth.ChangePassword(r.Context(), p, in.CurrentPassword, in.NewPassword); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) listTokens(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	ts, err := h.auth.ListTokens(r.Context(), p)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items(ts))
}

func (h *handlers) createToken(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var in struct {
		Name      string     `json:"name"`
		ExpiresAt *time.Time `json:"expiresAt"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	secret, t, err := h.auth.CreateToken(r.Context(), p, in.Name, in.ExpiresAt)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, struct {
		auth.Token
		Secret string `json:"token"`
	}{t, secret})
}

func (h *handlers) revokeToken(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	id, err := pathID(r, "id")
	if err == nil {
		err = h.auth.RevokeToken(r.Context(), p, id)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- users -----------------------------------------------------------------------

func (h *handlers) listUsers(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	us, err := h.auth.ListUsers(r.Context(), p)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items(us))
}

func (h *handlers) createUser(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var in auth.NewUser
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	u, err := h.auth.CreateUser(r.Context(), p, in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, u)
}

func (h *handlers) updateUser(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	id, err := pathID(r, "id")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in auth.UserUpdate
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	u, err := h.auth.UpdateUser(r.Context(), p, id, in)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// --- projects and members ----------------------------------------------------------

func (h *handlers) listProjects(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	ps, err := h.auth.ListProjects(r.Context(), p)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items(ps))
}

func (h *handlers) createProject(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	pr, err := h.auth.CreateProject(r.Context(), p, in.Name)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, pr)
}

// updateProject changes the project's settings (project:manage).
func (h *handlers) updateProject(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	var in struct {
		NotifyWorkflowID json.RawMessage `json:"notifyWorkflowId"`
	}
	var role auth.ProjectRole
	id, err := pathID(r, "id")
	if err == nil {
		role, err = h.auth.Authorize(r.Context(), p, id, auth.ProjectManage)
	}
	if err == nil {
		err = decode(r, &in)
	}
	var notify *uuid.UUID
	if err == nil && (in.NotifyWorkflowID == nil || json.Unmarshal(in.NotifyWorkflowID, &notify) != nil) {
		err = &badRequest{msg: "notifyWorkflowId is required: a workflow ID, or null for none"}
	}
	if err == nil && notify != nil {
		var ok bool
		if ok, err = h.store.ProjectHasWorkflows(r.Context(), p.TenantID, id, []uuid.UUID{*notify}); err == nil && !ok {
			err = &badRequest{msg: "notifyWorkflowId must be a workflow of the project"}
		}
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	pr, err := h.store.SetNotifyWorkflow(r.Context(), p.TenantID, id, notify)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, auth.ProjectOf(pr, role))
}

func (h *handlers) listMembers(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	id, err := pathID(r, "id")
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ms, err := h.auth.ListMembers(r.Context(), p, id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, items(ms))
}

func (h *handlers) setMember(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, user, err := projectAndUser(r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var in struct {
		Role auth.ProjectRole `json:"role"`
	}
	if err := decode(r, &in); err != nil {
		h.fail(w, r, err)
		return
	}
	m, err := h.auth.SetMember(r.Context(), p, project, user, in.Role)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (h *handlers) removeMember(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, user, err := projectAndUser(r)
	if err == nil {
		err = h.auth.RemoveMember(r.Context(), p, project, user)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func projectAndUser(r *http.Request) (uuid.UUID, uuid.UUID, error) {
	project, err := pathID(r, "id")
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	user, err := pathID(r, "userId")
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("user: %w", err)
	}
	return project, user, nil
}
