package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"hash"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/audit"
	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/store"
)

// auditable reports whether a request is recorded (ADR 0030): everything
// an agent token does, and every changing request by a person. Reads that
// an MCP tool call makes belong to its event, and the MCP server's own
// reads to list a token's tools are not actions.
func auditable(p auth.Principal, r *http.Request) bool {
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if read && audit.CoveredReads(r.Context()) {
		return false
	}
	return p.IsAgent() || !read
}

// secretBodies are routes whose request bodies carry passwords or
// credential data. Their body hash is not recorded: an unsalted hash of a
// guessable secret would let readers of the log find it offline.
var secretBodies = map[string]bool{
	"PUT /v1/me/password":                true,
	"POST /v1/users":                     true,
	"PATCH /v1/users/{id}":               true,
	"POST /v1/projects/{id}/credentials": true,
	"PATCH /v1/credentials/{id}":         true,
}

// audited runs next with an audit event written before it and completed
// after it. If the event cannot be written, the request is refused.
func (h *handlers) audited(w http.ResponseWriter, r *http.Request, p auth.Principal, next func(http.ResponseWriter, *http.Request, auth.Principal)) {
	ctx := r.Context()
	ev := &audit.Event{ID: uuid.Must(uuid.NewV7())}
	b := audit.Begin{ID: ev.ID, TenantID: p.TenantID, UserID: p.UserID, TokenID: p.TokenID, TokenKind: string(p.TokenKind),
		Via: audit.ViaAPI, Action: r.Pattern, Targets: pathTargets(r)}
	if parent, via, ok := audit.Parent(ctx); ok {
		b.ParentID, b.Via = &parent, via
	}
	if p.IsAgent() {
		for _, c := range p.Scope.Capabilities {
			b.Capabilities = append(b.Capabilities, string(c))
		}
		project := p.Scope.ProjectID
		b.ProjectID = &project
	}
	if err := h.store.BeginEvent(ctx, b); err != nil {
		h.log.ErrorContext(ctx, "audit event could not be written; request refused", "err", err, "action", r.Pattern)
		writeJSON(w, http.StatusServiceUnavailable, apiError{Code: "audit_unavailable", Message: "the action cannot be audited right now; try again later"})
		return
	}
	body := &hashingBody{rc: r.Body, h: sha256.New()}
	r.Body = body
	rec := &auditWriter{ResponseWriter: w, status: http.StatusOK}
	next(rec, r.WithContext(audit.WithEvent(ctx, ev)), p)

	end := audit.End{ID: ev.ID, TenantID: p.TenantID, ProjectID: ev.Project(), Targets: b.Targets, Status: rec.status}
	if loc := rec.Header().Get("Location"); loc != "" {
		end.Targets["location"] = loc
	}
	if body.n > 0 && !secretBodies[r.Pattern] {
		end.BodySHA256, end.BodyBytes = body.h.Sum(nil), body.n
	}
	if rec.status >= 400 {
		var e apiError
		if json.Unmarshal(rec.errBody.Bytes(), &e) == nil {
			end.ErrorCode, end.Error = e.Code, truncate(e.Message, 1000)
		}
	}
	if err := h.store.EndEvent(context.WithoutCancel(ctx), end); err != nil {
		h.log.ErrorContext(ctx, "audit event could not be completed", "err", err, "event", ev.ID)
	}
}

// pathTargets returns the request's path parameters by name.
func pathTargets(r *http.Request) map[string]string {
	out := map[string]string{}
	for rest := r.Pattern; ; {
		i := strings.IndexByte(rest, '{')
		if i < 0 {
			return out
		}
		j := strings.IndexByte(rest[i:], '}')
		if j < 0 {
			return out
		}
		name := strings.TrimSuffix(rest[i+1:i+j], "...")
		if v := r.PathValue(name); v != "" {
			out[name] = v
		}
		rest = rest[i+j+1:]
	}
}

// hashingBody hashes and counts what the handler reads of the body.
type hashingBody struct {
	rc io.ReadCloser
	h  hash.Hash
	n  int64
}

func (b *hashingBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	b.h.Write(p[:n])
	b.n += int64(n)
	return n, err
}

func (b *hashingBody) Close() error { return b.rc.Close() }

// auditWriter keeps the status and the start of an error answer.
type auditWriter struct {
	http.ResponseWriter
	status  int
	wrote   bool
	errBody bytes.Buffer
}

const maxAuditErrBody = 4096

func (a *auditWriter) WriteHeader(code int) {
	if !a.wrote {
		a.status, a.wrote = code, true
	}
	a.ResponseWriter.WriteHeader(code)
}

func (a *auditWriter) Write(p []byte) (int, error) {
	a.wrote = true
	if a.status >= 400 && a.errBody.Len() < maxAuditErrBody {
		a.errBody.Write(p[:min(len(p), maxAuditErrBody-a.errBody.Len())])
	}
	return a.ResponseWriter.Write(p)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (a *auditWriter) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// listProjectAudit lists a project's audit events (project:manage).
func (h *handlers) listProjectAudit(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	if err == nil {
		_, err = h.auth.Authorize(r.Context(), p, project, auth.ProjectManage)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.listAudit(w, r, p, &project)
}

// listTenantAudit lists the tenant's audit events (user:manage).
func (h *handlers) listTenantAudit(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	if !p.Can(auth.UserManage) {
		h.fail(w, r, auth.ErrForbidden)
		return
	}
	h.listAudit(w, r, p, nil)
}

func (h *handlers) listAudit(w http.ResponseWriter, r *http.Request, p auth.Principal, project *uuid.UUID) {
	q := r.URL.Query()
	f := store.AuditFilter{ProjectID: project, Via: q.Get("via")}
	var err error
	if f.Limit, err = queryInt(r, "limit", 50, 1, 200); err != nil {
		h.fail(w, r, err)
		return
	}
	if f.Via != "" && f.Via != audit.ViaAPI && f.Via != audit.ViaMCP && f.Via != audit.ViaApproval && f.Via != audit.ViaEngine {
		h.fail(w, r, &badRequest{msg: "via must be api, mcp, approval or engine"})
		return
	}
	for name, dst := range map[string]**uuid.UUID{"userId": &f.UserID, "tokenId": &f.TokenID, "cursor": &f.Before} {
		if v := q.Get(name); v != "" {
			id, perr := uuid.Parse(v)
			if perr != nil {
				h.fail(w, r, &badRequest{msg: name + " must be a UUID"})
				return
			}
			*dst = &id
		}
	}
	for name, dst := range map[string]**time.Time{"since": &f.Since, "until": &f.Until} {
		if v := q.Get(name); v != "" {
			t, perr := time.Parse(time.RFC3339, v)
			if perr != nil {
				h.fail(w, r, &badRequest{msg: name + " must be an RFC 3339 time"})
				return
			}
			*dst = &t
		}
	}
	limit := f.Limit
	f.Limit++
	events, err := h.store.AuditEvents(r.Context(), p.TenantID, f)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var next *string
	if len(events) > limit {
		events = events[:limit]
		c := events[limit-1].ID.String()
		next = &c
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": events, "nextCursor": next})
}
