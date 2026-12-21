package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/store/sqlcgen"
)

// EnsureTenant returns the tenant with slug, creating it (named name) if it
// does not exist. Used by `cocon run`; tenant administration proper comes
// with the API.
func (s *Store) EnsureTenant(ctx context.Context, slug, name string) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.Admin(ctx, func(q *sqlcgen.Queries) error {
		t, err := q.GetTenantBySlug(ctx, slug)
		if errors.Is(err, pgx.ErrNoRows) {
			t, err = q.CreateTenant(ctx, sqlcgen.CreateTenantParams{ID: uuid.Must(uuid.NewV7()), Slug: slug, Name: name})
		}
		id = t.ID
		return err
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("store: ensure tenant %s: %w", slug, err)
	}
	return id, nil
}

// EnsureProject returns the tenant's project with name, creating it if needed.
func (s *Store) EnsureProject(ctx context.Context, tenantID uuid.UUID, name string) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		p, err := q.GetProjectByName(ctx, name)
		if errors.Is(err, pgx.ErrNoRows) {
			p, err = q.CreateProject(ctx, sqlcgen.CreateProjectParams{ID: uuid.Must(uuid.NewV7()), TenantID: tenantID, Name: name})
		}
		id = p.ID
		return err
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("store: ensure project %s: %w", name, err)
	}
	return id, nil
}

// EnsureWorkflow creates the workflow unless a workflow with this ID exists.
func (s *Store) EnsureWorkflow(ctx context.Context, tenantID, projectID, workflowID uuid.UUID, name string) error {
	return s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		return q.EnsureWorkflow(ctx, sqlcgen.EnsureWorkflowParams{ID: workflowID, TenantID: tenantID, ProjectID: projectID, Name: name})
	})
}

// NodeRunSummary is one node run of an execution as reported to users.
type NodeRunSummary struct {
	NodeID    string `json:"nodeId"`
	Scope     string `json:"scope,omitempty"`
	Iteration int    `json:"iteration,omitempty"`
	Status    string `json:"status"`
	Attempt   int    `json:"attempt"`
	// CrashRecoveries counts how often the run was taken over after its
	// worker died (an expired lease on an idempotent node, ADR 0005).
	CrashRecoveries int             `json:"crashRecoveries,omitempty"`
	Error           json.RawMessage `json:"error,omitempty"`
	StartedAt       *time.Time      `json:"startedAt,omitempty"`
	FinishedAt      *time.Time      `json:"finishedAt,omitempty"`
	ItemCounts      map[string]int  `json:"itemCounts"`
	// Reused marks a run carried over from an earlier execution by a retry.
	Reused bool `json:"reused,omitempty"`
	// Metrics of the last attempt (absent for runs that did not complete).
	Metrics *RunMetrics `json:"metrics,omitempty"`
}

// NodeRuns lists the runs of an execution in creation order.
func (s *Store) NodeRuns(ctx context.Context, tenantID, executionID uuid.UUID) ([]NodeRunSummary, error) {
	var rows []sqlcgen.ListNodeRunsRow
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.ListNodeRuns(ctx, executionID)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("store: list node runs: %w", err)
	}
	out := make([]NodeRunSummary, len(rows))
	for i, r := range rows {
		n := NodeRunSummary{NodeID: r.NodeID, Scope: r.Scope, Iteration: int(r.Iteration), Status: r.Status,
			Attempt: int(r.Attempt), CrashRecoveries: int(r.CrashAttempt), Error: r.Error, ItemCounts: map[string]int{}, Reused: r.Reused}
		if r.StartedAt.Valid {
			n.StartedAt = &r.StartedAt.Time
		}
		if r.FinishedAt.Valid {
			n.FinishedAt = &r.FinishedAt.Time
		}
		if len(r.Metrics) > 0 {
			n.Metrics = &RunMetrics{}
			if err := json.Unmarshal(r.Metrics, n.Metrics); err != nil {
				return nil, fmt.Errorf("store: run metrics: %w", err)
			}
		}
		if err := json.Unmarshal(r.ItemCounts, &n.ItemCounts); err != nil {
			return nil, fmt.Errorf("store: item counts: %w", err)
		}
		out[i] = n
	}
	return out, nil
}

// ScratchWorkflow returns the hidden workflow that test runs of a key
// execute in (ADR 0028), creating it on first use.
func (s *Store) ScratchWorkflow(ctx context.Context, tenantID, projectID uuid.UUID, key string) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		id, err = q.EnsureScratchWorkflow(ctx, sqlcgen.EnsureScratchWorkflowParams{ID: uuid.Must(uuid.NewV7()), TenantID: tenantID,
			ProjectID: projectID, Name: "test: " + key, TestOf: pgtype.Text{String: key, Valid: true}})
		return err
	})
	return id, err
}
