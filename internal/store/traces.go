package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/store/sqlcgen"
)

// Trace statuses (ADR 0045).
const (
	TraceOpen      = "open"
	TraceSucceeded = "succeeded"
	TraceFailed    = "failed"
	TraceAbandoned = "abandoned"
)

// ActionWorkflowKey is the test_of value of a project's hidden workflow
// for agent actions; it can never be a workflow key, so it never collides
// with a test run's scratch workflow.
const ActionWorkflowKey = "*agent-actions"

// ErrTraceClosed reports a trace that is unknown, belongs to another token
// or task, or is no longer open (ended, or without a call for 24 hours).
var ErrTraceClosed = errors.New("store: the trace is not open")

// TraceCall links an agent execution to a trace: a new one (New) or an
// open one of the same token and task.
type TraceCall struct {
	ID        uuid.UUID
	New       bool
	ProjectID uuid.UUID
	Task      string
	TokenID   uuid.UUID
	UserID    uuid.UUID
}

// Trace is an agent's attempt at a task.
type Trace struct {
	ID         uuid.UUID  `json:"id"`
	ProjectID  uuid.UUID  `json:"projectId"`
	Task       string     `json:"task"`
	TokenID    uuid.UUID  `json:"tokenId"`
	Status     string     `json:"status"`
	Note       *string    `json:"note,omitempty"`
	Calls      int        `json:"calls"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastCallAt time.Time  `json:"lastCallAt"`
	EndedAt    *time.Time `json:"endedAt,omitempty"`
}

func toTrace(r sqlcgen.AgentTrace) Trace {
	t := Trace{ID: r.ID, ProjectID: r.ProjectID, Task: r.Task, TokenID: r.TokenID, Status: r.Status,
		Calls: int(r.Calls), CreatedAt: r.CreatedAt, LastCallAt: r.LastCallAt}
	if r.Note.Valid {
		t.Note = &r.Note.String
	}
	if r.EndedAt.Valid {
		t.EndedAt = &r.EndedAt.Time
	}
	return t
}

// ActionWorkflow returns the project's hidden workflow that agent actions
// execute in (ADR 0045), creating it on first use.
func (s *Store) ActionWorkflow(ctx context.Context, tenantID, projectID uuid.UUID) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		id, err = q.EnsureScratchWorkflow(ctx, sqlcgen.EnsureScratchWorkflowParams{ID: uuid.Must(uuid.NewV7()), TenantID: tenantID,
			ProjectID: projectID, Name: "agent actions", TestOf: pgtype.Text{String: ActionWorkflowKey, Valid: true}})
		return err
	})
	return id, err
}

// recordTraceCall creates the trace or counts the call, in the transaction
// that starts the execution.
func recordTraceCall(ctx context.Context, q *sqlcgen.Queries, tenantID uuid.UUID, c *TraceCall) error {
	if c.New {
		if err := q.InsertTrace(ctx, sqlcgen.InsertTraceParams{ID: c.ID, TenantID: tenantID, ProjectID: c.ProjectID,
			Task: c.Task, TokenID: c.TokenID, UserID: c.UserID}); err != nil {
			return fmt.Errorf("store: insert trace: %w", err)
		}
		return nil
	}
	task, err := q.TouchTrace(ctx, sqlcgen.TouchTraceParams{ID: c.ID, ProjectID: c.ProjectID, TokenID: c.TokenID})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && task != c.Task) {
		return ErrTraceClosed
	}
	if err != nil {
		return fmt.Errorf("store: touch trace: %w", err)
	}
	return nil
}

// Trace returns a trace with the IDs of its executions in call order.
func (s *Store) Trace(ctx context.Context, tenantID, id uuid.UUID) (Trace, []uuid.UUID, error) {
	var t sqlcgen.AgentTrace
	var execs []sqlcgen.TraceExecutionsRow
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		if t, err = q.GetTrace(ctx, id); err != nil {
			return err
		}
		execs, err = q.TraceExecutions(ctx, pgUUID(id))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Trace{}, nil, ErrNotFound
	}
	if err != nil {
		return Trace{}, nil, fmt.Errorf("store: trace: %w", err)
	}
	ids := make([]uuid.UUID, len(execs))
	for i, e := range execs {
		ids[i] = e.ID
	}
	return toTrace(t), ids, nil
}

// SucceededTraces returns the latest succeeded traces of a task, newest
// first.
func (s *Store) SucceededTraces(ctx context.Context, tenantID, projectID uuid.UUID, task string, limit int) ([]Trace, error) {
	return s.traces(ctx, tenantID, func(q *sqlcgen.Queries) ([]sqlcgen.AgentTrace, error) {
		return q.SucceededTraces(ctx, sqlcgen.SucceededTracesParams{ProjectID: projectID, Task: task, Limit: int32(limit)}) //nolint:gosec // bounded by the caller
	})
}

// TracesByID returns the given traces of a project, newest first; unknown
// IDs are left out.
func (s *Store) TracesByID(ctx context.Context, tenantID, projectID uuid.UUID, ids []uuid.UUID) ([]Trace, error) {
	return s.traces(ctx, tenantID, func(q *sqlcgen.Queries) ([]sqlcgen.AgentTrace, error) {
		return q.TracesByID(ctx, sqlcgen.TracesByIDParams{ProjectID: projectID, Ids: nonNilIDs(ids)})
	})
}

func (s *Store) traces(ctx context.Context, tenantID uuid.UUID, query func(*sqlcgen.Queries) ([]sqlcgen.AgentTrace, error)) ([]Trace, error) {
	var rows []sqlcgen.AgentTrace
	if err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = query(q)
		return err
	}); err != nil {
		return nil, fmt.Errorf("store: traces: %w", err)
	}
	out := make([]Trace, len(rows))
	for i, r := range rows {
		out[i] = toTrace(r)
	}
	return out, nil
}

// EndTrace closes an open trace of the token with an outcome (succeeded
// or failed).
func (s *Store) EndTrace(ctx context.Context, tenantID, projectID, tokenID, id uuid.UUID, outcome string, note *string) (Trace, error) {
	var t sqlcgen.AgentTrace
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		t, err = q.EndTrace(ctx, sqlcgen.EndTraceParams{ID: id, ProjectID: projectID, TokenID: tokenID, Status: outcome, Note: optText(deref(note))})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Trace{}, ErrTraceClosed
	}
	if err != nil {
		return Trace{}, fmt.Errorf("store: end trace: %w", err)
	}
	return toTrace(t), nil
}

// AbandonTraces closes up to limit traces without a call for 24 hours as
// abandoned, across tenants (retention). It returns the number closed.
func (s *Store) AbandonTraces(ctx context.Context, limit int) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx, "SELECT abandon_traces($1)", limit).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: abandon traces: %w", err)
	}
	return n, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
