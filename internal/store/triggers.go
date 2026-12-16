package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/trigger"
)

// Errors of activation and triggers.
var (
	// ErrTriggerConflict reports a trigger registration that another active
	// workflow already holds (for example the same webhook path).
	ErrTriggerConflict = errors.New("store: a trigger of this workflow conflicts with another active workflow")
	// ErrNotPublishedYet reports activating a workflow without a published version.
	ErrNotPublishedYet = errors.New("store: the workflow has no published version")
)

// DuplicateError reports a webhook delivery seen before; nothing was started.
type DuplicateError struct{ ExecutionID uuid.UUID }

func (e *DuplicateError) Error() string {
	return "store: duplicate delivery of execution " + e.ExecutionID.String()
}

// SetActive switches a workflow's triggers on or off. Activation needs a
// published version; regs are its trigger registrations.
func (s *Store) SetActive(ctx context.Context, tenantID, id uuid.UUID, active bool, regs trigger.Set) error {
	return s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		w, err := q.GetWorkflowForUpdate(ctx, id)
		if err != nil {
			return notFound(err)
		}
		if active && !w.PublishedVersionID.Valid {
			return ErrNotPublishedYet
		}
		if err := q.SetWorkflowActive(ctx, sqlcgen.SetWorkflowActiveParams{ID: id, Active: active}); err != nil {
			return err
		}
		if !active {
			if err := q.DeleteSchedules(ctx, id); err != nil {
				return err
			}
			return q.DeactivateWebhooks(ctx, id)
		}
		return syncTriggers(ctx, q, tenantID, id, regs)
	})
}

// syncTriggers makes regs the live registrations of an active workflow.
func syncTriggers(ctx context.Context, q *sqlcgen.Queries, tenantID, id uuid.UUID, regs trigger.Set) error {
	keep := make([]string, 0, len(regs.Webhooks))
	for _, wh := range regs.Webhooks {
		keep = append(keep, wh.NodeID)
	}
	if err := q.DeleteStaleWebhooks(ctx, sqlcgen.DeleteStaleWebhooksParams{WorkflowID: id, Keep: keep}); err != nil {
		return err
	}
	for _, wh := range regs.Webhooks {
		err := q.UpsertWebhook(ctx, sqlcgen.UpsertWebhookParams{TenantID: tenantID, WorkflowID: id, NodeID: wh.NodeID,
			Method: wh.Method, Path: wh.Path, GeneratedPath: randomPath()})
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return fmt.Errorf("%w: webhook %s %s", ErrTriggerConflict, wh.Method, wh.Path)
		}
		if err != nil {
			return fmt.Errorf("store: register webhook %s: %w", wh.NodeID, err)
		}
	}
	keep = keep[:0]
	for _, sc := range regs.Schedules {
		keep = append(keep, sc.NodeID)
	}
	if err := q.DeleteStaleSchedules(ctx, sqlcgen.DeleteStaleSchedulesParams{WorkflowID: id, Keep: keep}); err != nil {
		return err
	}
	now := time.Now()
	for _, sc := range regs.Schedules {
		if err := q.UpsertSchedule(ctx, sqlcgen.UpsertScheduleParams{TenantID: tenantID, WorkflowID: id, NodeID: sc.NodeID,
			Spec: sc.Spec.String(), Timezone: sc.Timezone, Overlap: sc.Overlap, NextRunAt: sc.Spec.First(now)}); err != nil {
			return fmt.Errorf("store: register schedule %s: %w", sc.NodeID, err)
		}
	}
	return nil
}

func randomPath() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// WebhookReg is a stored webhook registration.
type WebhookReg struct {
	NodeID string `json:"nodeId"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Active bool   `json:"active"`
}

// Webhooks lists a workflow's webhook registrations.
func (s *Store) Webhooks(ctx context.Context, tenantID, workflowID uuid.UUID) ([]WebhookReg, error) {
	var out []WebhookReg
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		rows, err := q.ListWebhooks(ctx, workflowID)
		for _, r := range rows {
			out = append(out, WebhookReg{NodeID: r.NodeID, Method: r.Method, Path: r.Path, Active: r.Active})
		}
		return err
	})
	return out, err
}

// WebhookTarget is what a webhook request resolves to.
type WebhookTarget struct {
	TenantID   uuid.UUID
	WorkflowID uuid.UUID
	NodeID     string
}

// ResolveWebhook finds the active webhook for a request across tenants
// (resolve_webhook bypasses RLS and returns ids only). ErrNotFound if none.
func (s *Store) ResolveWebhook(ctx context.Context, tenantSlug, method, path string) (WebhookTarget, error) {
	var t WebhookTarget
	err := s.pool.QueryRow(ctx, "SELECT tenant_id, workflow_id, node_id FROM resolve_webhook($1, $2, $3)", tenantSlug, method, path).
		Scan(&t.TenantID, &t.WorkflowID, &t.NodeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, fmt.Errorf("store: resolve webhook: %w", err)
	}
	return t, nil
}

// PurgeDeliveries deletes webhook deduplication keys older than age.
func (s *Store) PurgeDeliveries(ctx context.Context, age time.Duration) (int64, error) {
	var n int64
	err := s.pool.QueryRow(ctx, "SELECT purge_webhook_deliveries(make_interval(secs => $1))", age.Seconds()).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store: purge deliveries: %w", err)
	}
	return n, nil
}

// Response is the stored answer to a webhook request.
type Response struct {
	Status  int
	Headers map[string]string
	Body    []byte
}

// WebhookOutcome is what a waiting webhook request needs to know.
type WebhookOutcome struct {
	Status   string    // execution status
	Response *Response // set once a Respond to Webhook node answered
}

// WebhookOutcome loads the execution status and stored response.
func (s *Store) WebhookOutcome(ctx context.Context, tenantID, executionID uuid.UUID) (WebhookOutcome, error) {
	var o WebhookOutcome
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		ex, err := q.GetExecution(ctx, executionID)
		if err != nil {
			return notFound(err)
		}
		o.Status = ex.Status
		r, err := q.GetExecutionResponse(ctx, executionID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		o.Response = &Response{Status: int(r.Status), Body: r.Body}
		return json.Unmarshal(r.Headers, &o.Response.Headers)
	})
	return o, err
}

// LastMainOutput returns the main items of the node run that finished last
// (nil if no run has a main output).
func (s *Store) LastMainOutput(ctx context.Context, tenantID, executionID uuid.UUID) (json.RawMessage, error) {
	var items json.RawMessage
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		o, err := q.LastMainOutput(ctx, executionID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		items, err = s.outputItems(ctx, tenantID, o.Items, o.ItemsBlob)
		return err
	})
	return items, err
}

// ExecutionEventsChannel carries execution ids whose webhook outcome changed.
const ExecutionEventsChannel = "cocon_execution_events"

// ExecutionEvents fans execution notifications out to waiting requests.
type ExecutionEvents struct {
	store *Store
	mu    chanMap
}

// NewExecutionEvents returns a hub; Run must be running for it to deliver.
func NewExecutionEvents(s *Store) *ExecutionEvents {
	return &ExecutionEvents{store: s, mu: chanMap{subs: map[uuid.UUID]map[chan struct{}]bool{}}}
}

// Run listens until ctx ends, reconnecting after errors.
func (e *ExecutionEvents) Run(ctx context.Context, onError func(error)) {
	for ctx.Err() == nil {
		err := e.store.listen(ctx, ExecutionEventsChannel, func(payload string) {
			if payload == "" { // (re)connected: wake everyone to re-check
				e.mu.all()
				return
			}
			if id, err := uuid.Parse(payload); err == nil {
				e.mu.signal(id)
			}
		})
		if ctx.Err() != nil {
			return
		}
		onError(err)
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
	}
}

// Subscribe returns a channel signalled when the execution has news, and a
// function to unsubscribe.
func (e *ExecutionEvents) Subscribe(id uuid.UUID) (<-chan struct{}, func()) {
	return e.mu.add(id)
}

// TenantSlug returns the slug of a tenant (the first segment of its webhook URLs).
func (s *Store) TenantSlug(ctx context.Context, tenantID uuid.UUID) (string, error) {
	var slug string
	err := s.Admin(ctx, func(q *sqlcgen.Queries) error {
		t, err := q.GetTenant(ctx, tenantID)
		slug = t.Slug
		return notFound(err)
	})
	return slug, err
}

// ResumeToken returns a new random resume token (the capability in an
// execution's public resume URL).
func ResumeToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return hex.EncodeToString(b)
}
