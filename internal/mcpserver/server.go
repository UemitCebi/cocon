// Package mcpserver is the MCP server for agents (ADR 0029): a stateless
// Streamable HTTP endpoint whose tools depend on the agent token's
// capabilities. Tools call the REST API in-process with the agent's token,
// so the API's checks are the only ones.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"cocon.xebi.io/internal/audit"
	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/version"
)

// Config wires the server.
type Config struct {
	// API serves the /v1 routes; tools call it in-process.
	API http.Handler
	// Authenticate resolves a bearer token.
	Authenticate func(ctx context.Context, secret string) (auth.Principal, error)
	Log          *slog.Logger
	// RunWait bounds how long a run_<key> tool waits for the execution
	// (default 60s); longer runs return the execution ID to poll.
	RunWait time.Duration
	// Poll is the status polling interval of run tools (default 200ms).
	Poll time.Duration
	// Audit records every tool call (ADR 0030); nil records nothing.
	Audit audit.Recorder
}

type principalKey struct{}

// maxBody bounds an MCP request, like a deploy (many workflows at once).
const maxBody = 16 << 20

// instructions tell agents how cocon works.
const instructions = `cocon runs workflows: JSON definitions of nodes and connections, identified by keys such as "billing/sync-invoices".
- Read: list_workflows, get_workflow, list_executions, get_execution, get_node_output, describe_node_types.
- Author: read get_authoring_guide first (definition format, expressions, fixtures). export_workflows returns the drafts in source form (credentials by name, workflows by "key:"). Change them, check them with validate_workflow, test them with run_tests (fixtures pin nodes that reach other systems), and save drafts with deploy. A person publishes.
- Diagnose a failed run: get_execution, get_node_output, then record_fixture to turn it into a test.
- Invoke: each published workflow you may run is a tool named run_<key> ("/" becomes "_"); run_workflow runs one by key, also when it was published after you connected.
- Act: with call_node you run one node (an HTTP request, a query, a mail) with the project's credentials by name, under a task name you keep stable for the same kind of work; each attempt is a trace you close with end_trace. Prefer a run_<key> tool when a published workflow does the job.
- Crystallize: when a task has succeeded at least 3 times the same way, propose_workflow (author) turns its traces into a workflow draft with fixtures, to review, test and deploy like any other.
- Approvals: a project's approval policies (list_approval_policies) can make a run, deploy, publish or call_node wait for a person. Such a call returns an approval instead of acting; tell your user, and follow it with get_approval. request_publish asks for a publish when a policy allows it.
Errors explain what to change; nodes never return credentials.`

// projectNote tells the agent its project, for example for the cocon.json
// of a repository ({"project": "<id>"}).
func projectNote(id uuid.UUID) string {
	return "\nYour token's project: " + id.String() + ` (in a repository's cocon.json: {"project": "` + id.String() + `"}).`
}

// New returns the /mcp handler. Only agent tokens are accepted.
func New(cfg Config) http.Handler {
	if cfg.RunWait <= 0 {
		cfg.RunWait = 60 * time.Second
	}
	if cfg.Poll <= 0 {
		cfg.Poll = 200 * time.Millisecond
	}
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		p, _ := r.Context().Value(principalKey{}).(auth.Principal)
		token, _ := bearer(r)
		return cfg.server(r.Context(), p, apiCall{api: cfg.API, token: token})
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secret, ok := bearer(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="cocon"`)
			writeError(w, http.StatusUnauthorized, "unauthenticated", "an agent token (cca_…) is required")
			return
		}
		p, err := cfg.Authenticate(r.Context(), secret)
		switch {
		case errors.Is(err, auth.ErrUnauthenticated):
			w.Header().Set("WWW-Authenticate", `Bearer realm="cocon"`)
			writeError(w, http.StatusUnauthorized, "unauthenticated", err.Error())
			return
		case err != nil:
			cfg.Log.ErrorContext(r.Context(), "mcp authentication failed", "err", err)
			writeError(w, http.StatusInternalServerError, "internal", "internal error")
			return
		case !p.IsAgent():
			writeError(w, http.StatusForbidden, "forbidden", "the MCP endpoint accepts agent tokens only; issue one with POST /v1/projects/{id}/agent-tokens")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	})
}

// server builds the MCP server of one request: the tools follow the token's
// capabilities.
func (cfg Config) server(ctx context.Context, p auth.Principal, api apiCall) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "cocon", Title: "cocon", Version: version.Version},
		&mcp.ServerOptions{Instructions: instructions + projectNote(p.Scope.ProjectID)})
	t := tools{cfg: cfg, p: p, api: api, project: p.Scope.ProjectID.String()}
	reads := p.Scope.Has(auth.CapDiagnose) || p.Scope.Has(auth.CapAuthor)
	act := p.Scope.Has(auth.CapAct)
	if reads || act || p.Scope.Has(auth.CapInvoke) {
		t.addReadTools(s, reads)
	}
	if act {
		if !reads {
			t.addNodeTypes(s)
			t.addGuide(s)
			t.addPolicies(s)
		}
		t.addActTools(s)
	}
	if p.Scope.Has(auth.CapAuthor) {
		t.addAuthorTools(s)
	}
	if p.Scope.Has(auth.CapInvoke) {
		t.addRunWorkflow(s)
		// Listing the run tools is not an action of the agent (ADR 0030).
		if err := t.addRunTools(audit.WithCoveredReads(ctx), s); err != nil {
			cfg.Log.WarnContext(ctx, "mcp: listing invocable workflows failed", "err", err)
		}
	}
	return s
}

func bearer(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		return "", false
	}
	return strings.TrimSpace(token), true
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "message": msg})
}
