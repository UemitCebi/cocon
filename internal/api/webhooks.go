package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime"
	"net/http"
	pathpkg "path"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/nodes/webhook"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/trigger"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
)

// WebhookConfig configures the webhook endpoint (ADR 0023).
type WebhookConfig struct {
	PublicURL       string        // base of webhook URLs (default http://localhost:8080)
	MaxBody         int64         // request body limit in bytes (default 1 MiB)
	RateLimit       int           // default requests per minute per webhook (default 600)
	ResponseTimeout time.Duration // wait for the workflow's answer (default 30s)
}

func (c WebhookConfig) withDefaults() WebhookConfig {
	if c.PublicURL == "" {
		c.PublicURL = "http://localhost:8080"
	}
	if c.MaxBody <= 0 {
		c.MaxBody = 1 << 20
	}
	if c.RateLimit <= 0 {
		c.RateLimit = 600
	}
	if c.ResponseTimeout <= 0 {
		c.ResponseTimeout = 30 * time.Second
	}
	return c
}

// regsOf returns the trigger registrations of a stored version.
func (h *handlers) regsOf(ctx context.Context, tenantID, workflowID uuid.UUID, versionID string) (trigger.Set, error) {
	def, err := h.store.LoadDefinition(ctx, tenantID, workflowID, versionID)
	if err != nil {
		return trigger.Set{}, err
	}
	regs, issues := trigger.Collect(def)
	if issues.HasErrors() {
		return regs, issues.Err()
	}
	return regs, nil
}

func (h *handlers) activate(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowPublish)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !row.PublishedVersionID.Valid {
		h.fail(w, r, store.ErrNotPublishedYet)
		return
	}
	regs, err := h.regsOf(r.Context(), p.TenantID, row.ID, row.PublishedVersionID.String)
	if err == nil {
		err = h.store.SetActive(r.Context(), p.TenantID, row.ID, true, regs)
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.writeTriggers(w, r, p.TenantID, row.ID, true)
}

func (h *handlers) deactivate(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowPublish)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.store.SetActive(r.Context(), p.TenantID, row.ID, false, trigger.Set{}); err != nil {
		h.fail(w, r, err)
		return
	}
	h.writeTriggers(w, r, p.TenantID, row.ID, false)
}

func (h *handlers) listTriggers(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	row, err := h.workflowFor(r, p, auth.WorkflowRead)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.writeTriggers(w, r, p.TenantID, row.ID, row.Active)
}

// Trigger is a live (or inactive) trigger registration of a workflow.
type Trigger struct {
	NodeID string `json:"nodeId"`
	Type   string `json:"type"` // webhook | schedule
	Method string `json:"method,omitempty"`
	URL    string `json:"url,omitempty"`
	// Schedules (only while active).
	Spec      string     `json:"spec,omitempty"`
	Timezone  string     `json:"timezone,omitempty"`
	Overlap   string     `json:"overlap,omitempty"`
	NextRunAt *time.Time `json:"nextRunAt,omitempty"`
	LastRunAt *time.Time `json:"lastRunAt,omitempty"`
	Active    bool       `json:"active"`
}

func (h *handlers) writeTriggers(w http.ResponseWriter, r *http.Request, tenantID, workflowID uuid.UUID, active bool) {
	slug, err := h.store.TenantSlug(r.Context(), tenantID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	hooks, err := h.store.Webhooks(r.Context(), tenantID, workflowID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	scheds, err := h.store.Schedules(r.Context(), tenantID, workflowID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := []Trigger{}
	for _, wh := range hooks {
		out = append(out, Trigger{NodeID: wh.NodeID, Type: "webhook", Method: wh.Method,
			URL: h.webhooks.PublicURL + "/v1/hooks/" + slug + "/" + wh.Path, Active: wh.Active && active})
	}
	for _, sc := range scheds {
		out = append(out, Trigger{NodeID: sc.NodeID, Type: "schedule", Spec: sc.Spec, Timezone: sc.Timezone, Overlap: sc.Overlap,
			NextRunAt: &sc.NextRunAt, LastRunAt: sc.LastRunAt, Active: active})
	}
	writeJSON(w, http.StatusOK, map[string]any{"active": active, "triggers": out})
}

// hook serves /v1/hooks/{tenant}/{path...}: an unauthenticated request that
// starts the workflow behind an active webhook (ADR 0023).
func (h *handlers) hook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	path := r.PathValue("path")
	target, err := h.store.ResolveWebhook(ctx, r.PathValue("tenant"), r.Method, path)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, apiError{Code: "not_found", Message: "no active webhook at this URL"})
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	wf, err := h.store.Workflow(ctx, target.TenantID, target.WorkflowID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	version := wf.PublishedVersionID.String
	g, err := h.engine.Graph(ctx, target.TenantID, target.WorkflowID, version)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	node, ok := g.Node(target.NodeID)
	if !ok || !trigger.IsWebhook(node.Def) {
		writeJSON(w, http.StatusNotFound, apiError{Code: "not_found", Message: "no active webhook at this URL"})
		return
	}
	opts, err := trigger.ParseWebhook(node.Def)
	if err != nil {
		h.fail(w, r, err)
		return
	}

	limit := opts.RateLimitPerMinute
	if limit == 0 {
		limit = h.webhooks.RateLimit
	}
	if wait, ok := h.limiter.allow(target.WorkflowID.String()+"/"+target.NodeID, limit); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeJSON(w, http.StatusTooManyRequests, apiError{Code: "rate_limited", Message: "too many requests for this webhook"})
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.webhooks.MaxBody))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeJSON(w, http.StatusRequestEntityTooLarge, apiError{Code: "too_large", Message: "the request body is too large"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{Code: "invalid", Message: "cannot read the request body"})
		return
	}

	var drop string
	if ref, ok := node.Def.Credentials["auth"]; ok {
		if drop, err = h.authenticateHook(ctx, target, ref, r.Header, body); err != nil {
			if errors.Is(err, webhook.ErrUnauthorized) {
				writeJSON(w, http.StatusUnauthorized, apiError{Code: "unauthenticated", Message: "webhook authentication failed"})
				return
			}
			h.log.WarnContext(ctx, "webhook authentication not possible", "workflow_id", target.WorkflowID, "node_id", target.NodeID, "err", err)
			writeJSON(w, http.StatusUnauthorized, apiError{Code: "unauthenticated", Message: "webhook authentication failed"})
			return
		}
	}

	var items []sdk.Item
	if webhook.IsBinary(r.Header.Get("Content-Type"), body) {
		mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		var name string
		if _, ps, err := mime.ParseMediaType(r.Header.Get("Content-Disposition")); err == nil && ps["filename"] != "" {
			name = pathpkg.Base(ps["filename"])
		}
		ref, err := h.store.PutBlob(ctx, target.TenantID, bytes.NewReader(body), sdk.BlobMeta{MimeType: mt, FileName: name})
		switch {
		case err == nil:
			items = []sdk.Item{{JSON: webhook.Item(r, path, nil, drop), Binary: map[string]sdk.BlobRef{"data": ref}}}
		case !errors.Is(err, store.ErrNoBlobStore): // without a blob store the body stays inline (bodyBase64)
			h.fail(w, r, err)
			return
		}
	}
	input, _ := json.Marshal(webhook.Item(r, path, body, drop)) // plain maps: cannot fail
	var dedup string
	if opts.DedupHeader != "" {
		dedup = r.Header.Get(opts.DedupHeader)
	}
	id := uuid.Must(uuid.NewV7())
	var events <-chan struct{}
	if opts.ResponseMode != trigger.RespondImmediately && h.events != nil {
		ch, unsubscribe := h.events.Subscribe(id) // before starting: no notification is missed
		defer unsubscribe()
		events = ch
	}
	_, err = h.engine.Start(ctx, runner.StartRequest{TenantID: target.TenantID, WorkflowID: target.WorkflowID, VersionID: version,
		TriggerNodeID: target.NodeID, Input: input, Items: items, Mode: "webhook", ExecutionID: id, DedupKey: dedup})
	var dup *store.DuplicateError
	if errors.As(err, &dup) {
		writeJSON(w, http.StatusOK, map[string]any{"executionId": dup.ExecutionID, "duplicate": true})
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if opts.ResponseMode == trigger.RespondImmediately {
		writeJSON(w, http.StatusAccepted, map[string]any{"executionId": id})
		return
	}
	h.awaitAnswer(w, r, target.TenantID, id, opts, events)
}

// authenticateHook checks the request with the trigger's credential.
func (h *handlers) authenticateHook(ctx context.Context, t store.WebhookTarget, ref workflow.CredentialRef, header http.Header, body []byte) (string, error) {
	if h.vault == nil {
		return "", errors.New("credentials are not configured")
	}
	id, err := uuid.Parse(ref.ID)
	if err != nil {
		return "", err
	}
	res, err := h.vault.ForWorkflow(ctx, t.TenantID, t.WorkflowID, id)
	if err != nil {
		return "", err
	}
	if !slices.Contains(webhook.AuthTypes, res.Credential.Type) {
		return "", errors.New("credential type " + res.Credential.Type + " cannot authenticate webhooks")
	}
	return webhook.Authenticate(res.Credential, header, body, time.Now())
}

// awaitAnswer waits for the workflow's answer (responseNode or lastNode)
// and writes it; after the response timeout the caller gets 202.
func (h *handlers) awaitAnswer(w http.ResponseWriter, r *http.Request, tenantID, id uuid.UUID, opts trigger.Webhook, events <-chan struct{}) {
	ctx := r.Context()
	timeout := time.NewTimer(h.webhooks.ResponseTimeout)
	defer timeout.Stop()
	poll := time.Second // safety net for missed notifications
	if events == nil {
		poll = 100 * time.Millisecond
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		o, err := h.store.WebhookOutcome(ctx, tenantID, id)
		if err != nil {
			h.fail(w, r, err)
			return
		}
		if done := h.writeOutcome(w, r, tenantID, id, opts, o); done {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-timeout.C:
			writeJSON(w, http.StatusAccepted, map[string]any{"executionId": id})
			return
		case <-events:
		case <-ticker.C:
		}
	}
}

// writeOutcome answers if the outcome allows it and reports whether it did.
func (h *handlers) writeOutcome(w http.ResponseWriter, r *http.Request, tenantID, id uuid.UUID, opts trigger.Webhook, o store.WebhookOutcome) bool {
	if opts.ResponseMode == trigger.RespondNode && o.Response != nil {
		for k, v := range maps.All(o.Response.Headers) {
			w.Header().Set(k, v)
		}
		w.Header().Set("X-Cocon-Execution-Id", id.String())
		w.WriteHeader(o.Response.Status)
		_, _ = w.Write(o.Response.Body)
		return true
	}
	switch o.Status {
	case "succeeded":
		if opts.ResponseMode == trigger.RespondLastNode {
			items, err := h.store.LastMainOutput(r.Context(), tenantID, id)
			if err != nil {
				h.fail(w, r, err)
				return true
			}
			w.Header().Set("X-Cocon-Execution-Id", id.String())
			writeJSON(w, http.StatusOK, lastNodeBody(items, opts.ResponseData))
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"executionId": id, "status": o.Status})
		return true
	case "failed", "cancelled":
		writeJSON(w, http.StatusInternalServerError, map[string]any{"executionId": id, "status": o.Status})
		return true
	}
	return false
}

// lastNodeBody is the first item's JSON (or {} without items), or the JSON
// of all items.
func lastNodeBody(raw json.RawMessage, data string) any {
	var items []sdk.Item
	_ = json.Unmarshal(raw, &items) // stored by the engine
	if data == "allItems" {
		out := make([]map[string]any, len(items))
		for i, it := range items {
			out[i] = it.JSON
		}
		return out
	}
	if len(items) == 0 || items[0].JSON == nil {
		return map[string]any{}
	}
	return items[0].JSON
}

// rateLimiter is a token bucket per key (per API process, ADR 0023):
// limit requests per minute, refilled continuously, burst = limit.
type rateLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newRateLimiter(now func() time.Time) *rateLimiter {
	return &rateLimiter{now: now, buckets: map[string]*bucket{}}
}

// allow takes a token; when none is left it reports how long until one is.
func (l *rateLimiter) allow(key string, perMinute int) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	capacity := float64(perMinute)
	rate := capacity / 60 // tokens per second
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) > 10000 {
			l.evict(now)
		}
		b = &bucket{tokens: capacity, last: now}
		l.buckets[key] = b
	}
	b.tokens = min(capacity, b.tokens+now.Sub(b.last).Seconds()*rate)
	b.last = now
	if b.tokens < 1 {
		return time.Duration((1 - b.tokens) / rate * float64(time.Second)), false
	}
	b.tokens--
	return 0, true
}

// evict drops buckets idle for over a minute (they would be full anyway).
func (l *rateLimiter) evict(now time.Time) {
	for k, b := range l.buckets {
		if now.Sub(b.last) > time.Minute {
			delete(l.buckets, k)
		}
	}
}
