// Package api implements the HTTP API (contract: api/openapi.yaml).
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/mcpserver"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/ui"
	"cocon.xebi.io/internal/version"
)

// Pinger reports whether a dependency is reachable.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Deps are the services the handlers use. Without Auth only the
// operational endpoints are served (e.g. in tests); with Auth, Store,
// Engine, Vault and Registry are required as well.
type Deps struct {
	DB       Pinger
	Auth     *auth.Service
	Store    *store.Store
	Engine   *runner.Engine
	Vault    *credential.Vault
	Registry *registry.Registry
	// HTTP receives a measurement per request (optional; internal/metrics).
	HTTP HTTPObserver
	// Events wakes webhook requests that wait for an answer (optional; they
	// poll without it). The caller runs it.
	Events *store.ExecutionEvents
	// Webhooks configures the webhook endpoint (zero values get defaults).
	Webhooks WebhookConfig
	// MCPRunWait bounds how long MCP run tools wait for an execution
	// (default 60s).
	MCPRunWait time.Duration
}

// HTTPObserver records API requests. route is the matched ServeMux pattern
// ("" when no route matched).
type HTTPObserver interface {
	ObserveHTTP(method, route string, status int, d time.Duration)
}

// NewHandler returns the root HTTP handler.
func NewHandler(log *slog.Logger, d Deps) http.Handler {
	db := d.DB
	mux := http.NewServeMux()
	// Operational endpoints (public, listed in opsRoutes for the contract test).
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			log.WarnContext(ctx, "readiness check failed", "err", err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /v1/version", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"version": version.Version, "commit": version.Commit})
	})
	if d.Auth != nil {
		// The review view (ADR 0033): static files that use the API below.
		mux.Handle("GET "+ui.Prefix, ui.Handler())
		mux.HandleFunc("GET /ui", ui.Redirect)
		mux.HandleFunc("GET /{$}", ui.Redirect)
		wc := d.Webhooks.withDefaults()
		h := &handlers{auth: d.Auth, log: log, store: d.Store, engine: d.Engine, vault: d.Vault, registry: d.Registry,
			events: d.Events, webhooks: wc, limiter: newRateLimiter(time.Now), mux: mux}
		for _, r := range h.routes() {
			mux.Handle(strings.TrimSpace(r.method+" "+r.path), r.handler)
		}
		// The MCP server for agents (ADR 0029); its tools call the routes
		// above in-process with the agent's token.
		mux.Handle(mcpRoute, mcpserver.New(mcpserver.Config{API: mux, Authenticate: d.Auth.Authenticate, Log: log, RunWait: d.MCPRunWait,
			Audit: d.Store}))
	}
	return recoverer(log, accessLog(log, d.HTTP, mux))
}

// mcpRoute is the MCP endpoint (Streamable HTTP; POST in stateless mode).
const mcpRoute = "/mcp"

// opsRoutes are the public operational routes registered above.
var opsRoutes = []string{"GET /healthz", "GET /readyz", "GET /v1/version"}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// accessLog logs every request and reports it to obs (optional). The mux
// sets r.Pattern on the same request, so the route is known afterwards.
func accessLog(log *slog.Logger, obs HTTPObserver, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		d := time.Since(start)
		attrs := []any{"method", r.Method, "path", r.URL.Path, "route", r.Pattern, "status", rec.status, "duration", d}
		if span := trace.SpanFromContext(r.Context()); span.SpanContext().IsValid() {
			if r.Pattern != "" {
				span.SetName(r.Pattern) // e.g. "GET /v1/workflows/{id}"
			}
			attrs = append(attrs, "trace_id", span.SpanContext().TraceID().String())
		}
		log.InfoContext(r.Context(), "http request", attrs...)
		if obs != nil {
			obs.ObserveHTTP(r.Method, r.Pattern, rec.status, d)
		}
	})
}

func recoverer(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(v)
				}
				log.ErrorContext(r.Context(), "panic in handler", "panic", v, "path", r.URL.Path)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"status": "internal error"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}
