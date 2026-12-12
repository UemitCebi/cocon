package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/store/sqlcgen"
)

// Errors of resuming.
var (
	// ErrNotWaiting reports a resume request without a matching resumable wait.
	ErrNotWaiting = errors.New("store: no resumable node run is waiting")
	// ErrAmbiguousResume reports several resumable waits when no node was named.
	ErrAmbiguousResume = errors.New("store: several node runs are waiting; name the node to resume")
)

// DueWait is an execution with waits whose time has come.
type DueWait struct {
	TenantID    uuid.UUID
	ExecutionID uuid.UUID
}

// DueWaits lists executions with due waits across tenants (due_waits
// bypasses RLS and returns ids only).
func (s *Store) DueWaits(ctx context.Context, limit int) ([]DueWait, error) {
	rows, err := s.pool.Query(ctx, "SELECT tenant_id, execution_id FROM due_waits($1)", limit)
	if err != nil {
		return nil, fmt.Errorf("store: due waits: %w", err)
	}
	due, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (DueWait, error) {
		var d DueWait
		err := r.Scan(&d.TenantID, &d.ExecutionID)
		return d, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: due waits: %w", err)
	}
	return due, nil
}

// WakeDue requeues the execution's waits whose time has come (reason timer,
// or timeout for resumable waits) and returns how many it woke.
func (s *Store) WakeDue(ctx context.Context, d DueWait) (int, error) {
	var n int
	err := s.InTenant(ctx, d.TenantID, func(q *sqlcgen.Queries) error {
		if _, err := q.LockExecution(ctx, d.ExecutionID); err != nil {
			return notFound(err)
		}
		ids, err := q.WakeDueNodeRuns(ctx, d.ExecutionID)
		if err != nil {
			return fmt.Errorf("store: wake: %w", err)
		}
		n = len(ids)
		if n == 0 {
			return nil
		}
		return q.SetExecutionLiveStatus(ctx, sqlcgen.SetExecutionLiveStatusParams{ID: d.ExecutionID, Status: "running"})
	})
	return n, err
}

// ResumeTenant resolves a public resume URL: the execution's tenant if the
// token matches, else ErrNotFound.
func (s *Store) ResumeTenant(ctx context.Context, executionID uuid.UUID, token string) (uuid.UUID, error) {
	var tenant *uuid.UUID
	err := s.pool.QueryRow(ctx, "SELECT resume_tenant($1, $2)", executionID, token).Scan(&tenant)
	if err != nil {
		return uuid.Nil, fmt.Errorf("store: resume tenant: %w", err)
	}
	if tenant == nil {
		return uuid.Nil, ErrNotFound
	}
	return *tenant, nil
}

// ResumeRequest wakes a resumable wait.
type ResumeRequest struct {
	TenantID    uuid.UUID
	ExecutionID uuid.UUID
	NodeID      string          // "" when exactly one resumable run waits
	Data        json.RawMessage // passed to the node (JSON value; empty: null)
	By          string          // who resumed: a user id or "resumeUrl"
}

// Resumed is the resume record a woken node reads (node_runs.resume).
type Resumed struct {
	Reason string          `json:"reason"` // timer | resumed | timeout
	Data   json.RawMessage `json:"data,omitempty"`
	By     string          `json:"by,omitempty"`
	At     time.Time       `json:"at"`
}

// Resume wakes the resumable wait of a node (ErrNotWaiting,
// ErrAmbiguousResume; ErrNotFound for an unknown execution) and returns the
// node id it woke.
func (s *Store) Resume(ctx context.Context, r ResumeRequest) (string, error) {
	var woke string
	err := s.InTenant(ctx, r.TenantID, func(q *sqlcgen.Queries) error {
		ex, err := q.LockExecution(ctx, r.ExecutionID)
		if err != nil {
			return notFound(err)
		}
		if !Live(ex.Status) || ex.CancelRequestedAt.Valid {
			return ErrNotWaiting
		}
		runs, err := q.WaitingRuns(ctx, r.ExecutionID)
		if err != nil {
			return err
		}
		var match []sqlcgen.WaitingRunsRow
		for _, w := range runs {
			if w.Resumable && (r.NodeID == "" || w.NodeID == r.NodeID) {
				match = append(match, w)
			}
		}
		switch {
		case len(match) == 0:
			return ErrNotWaiting
		case len(match) > 1 && r.NodeID == "":
			return ErrAmbiguousResume
		}
		data := r.Data
		if len(data) == 0 {
			data = json.RawMessage("null")
		}
		rec, err := json.Marshal(Resumed{Reason: "resumed", Data: data, By: r.By, At: time.Now().UTC()})
		if err != nil {
			return fmt.Errorf("store: resume data: %w", err)
		}
		// Inside a loop the same node can wait in one scope at a time; take
		// the oldest if several match.
		n, err := q.ResumeNodeRun(ctx, sqlcgen.ResumeNodeRunParams{ID: match[0].ID, Resume: rec})
		if err != nil {
			return fmt.Errorf("store: resume: %w", err)
		}
		if n == 0 {
			return ErrNotWaiting
		}
		woke = match[0].NodeID
		return q.SetExecutionLiveStatus(ctx, sqlcgen.SetExecutionLiveStatusParams{ID: r.ExecutionID, Status: "running"})
	})
	return woke, err
}
