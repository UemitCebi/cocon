package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/store/sqlcgen"
)

// DueErrorTrigger is a failed execution whose error workflow has not been
// started yet (ADR 0024).
type DueErrorTrigger struct {
	TenantID    uuid.UUID
	ExecutionID uuid.UUID
}

// DueErrorTriggers lists pending error triggers across tenants, oldest first.
func (s *Store) DueErrorTriggers(ctx context.Context, limit int) ([]DueErrorTrigger, error) {
	rows, err := s.pool.Query(ctx, "SELECT tenant_id, execution_id FROM due_error_triggers($1)", limit)
	if err != nil {
		return nil, fmt.Errorf("store: due error triggers: %w", err)
	}
	due, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (DueErrorTrigger, error) {
		var d DueErrorTrigger
		err := r.Scan(&d.TenantID, &d.ExecutionID)
		return d, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: due error triggers: %w", err)
	}
	return due, nil
}

// FailedExecution describes a failed execution to its error workflow.
type FailedExecution struct {
	ID           uuid.UUID
	WorkflowID   uuid.UUID
	WorkflowName string
	VersionID    string
	Mode         string
	Error        json.RawMessage // the execution's error, else the failed node's error; may be nil
	LastNode     string          // the node that failed; may be empty
}

// ErrorFiring is what the caller needs to build the error workflow's execution.
type ErrorFiring struct {
	WorkflowID uuid.UUID // the error workflow
	VersionID  string    // its published version
	Failed     FailedExecution
}

// failedExecution describes a failed execution and returns its workflow.
func failedExecution(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID) (sqlcgen.Workflow, FailedExecution, error) {
	exec, err := q.GetExecution(ctx, id)
	if err != nil {
		return sqlcgen.Workflow{}, FailedExecution{}, fmt.Errorf("store: load execution: %w", err)
	}
	src, err := q.GetWorkflow(ctx, exec.WorkflowID)
	if err != nil {
		return sqlcgen.Workflow{}, FailedExecution{}, fmt.Errorf("store: load workflow: %w", err)
	}
	failed := FailedExecution{ID: exec.ID, WorkflowID: exec.WorkflowID, WorkflowName: src.Name, VersionID: exec.VersionID, Mode: exec.Mode, Error: exec.Error}
	last, err := q.LastFailedNode(ctx, exec.ID)
	switch {
	case err == nil:
		failed.LastNode = last.NodeID
		if failed.Error == nil {
			failed.Error = last.Error
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return src, failed, fmt.Errorf("store: last failed node: %w", err)
	}
	return src, failed, nil
}

// ErrErrorWorkflow reports an error workflow that cannot be started. The
// reason is recorded on the trigger, which is not retried.
var ErrErrorWorkflow = errors.New("store: error workflow cannot be started")

// FireErrorTrigger claims a pending error trigger (FOR UPDATE SKIP LOCKED)
// and starts the error workflow with the params build returns, in one
// transaction. It returns the new execution's ID, or uuid.Nil if the trigger
// was claimed elsewhere or the error workflow cannot be started; the latter
// is recorded on the trigger and returned as an ErrErrorWorkflow error.
func (s *Store) FireErrorTrigger(ctx context.Context, d DueErrorTrigger, build func(ErrorFiring) (StartParams, error), plan PlanFunc) (uuid.UUID, error) {
	var started uuid.UUID
	var failure error
	err := s.InTenant(ctx, d.TenantID, func(q *sqlcgen.Queries) error {
		t, err := q.LockErrorTrigger(ctx, d.ExecutionID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: lock error trigger: %w", err)
		}
		fail := func(format string, args ...any) error {
			failure = fmt.Errorf("%w: "+format, append([]any{ErrErrorWorkflow}, args...)...)
			msg := failure.Error()
			return q.ErrorTriggerHandled(ctx, sqlcgen.ErrorTriggerHandledParams{ExecutionID: t.ExecutionID, Failure: pgtype.Text{String: msg, Valid: true}})
		}
		src, failed, err := failedExecution(ctx, q, t.ExecutionID)
		if err != nil {
			return err
		}
		target, err := q.GetWorkflow(ctx, t.ErrorWorkflowID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return fail("workflow %s not found", t.ErrorWorkflowID)
		case err != nil:
			return fmt.Errorf("store: load error workflow: %w", err)
		case target.ProjectID != src.ProjectID:
			return fail("workflow %s is in another project", t.ErrorWorkflowID)
		case !target.PublishedVersionID.Valid:
			return fail("workflow %s is not published", t.ErrorWorkflowID)
		}
		p, err := build(ErrorFiring{WorkflowID: target.ID, VersionID: target.PublishedVersionID.String, Failed: failed})
		if err != nil {
			if ctx.Err() != nil {
				return err
			}
			return fail("%v", err)
		}
		if err := startExecution(ctx, q, p, plan); err != nil {
			return err
		}
		started = p.ExecutionID
		return q.ErrorTriggerHandled(ctx, sqlcgen.ErrorTriggerHandledParams{ExecutionID: t.ExecutionID, ErrorExecutionID: pgUUID(p.ExecutionID)})
	})
	if err != nil {
		return uuid.Nil, err
	}
	return started, failure
}

// ErrorTrigger is the outcome of an execution's error trigger.
type ErrorTrigger struct {
	WorkflowID       uuid.UUID
	Pending          bool
	ErrorExecutionID *uuid.UUID
	Failure          string
}

// ErrorTriggerOf returns the error trigger of an execution, or nil if it has none.
func (s *Store) ErrorTriggerOf(ctx context.Context, tenantID, executionID uuid.UUID) (*ErrorTrigger, error) {
	var out *ErrorTrigger
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		t, err := q.GetErrorTrigger(ctx, executionID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: error trigger: %w", err)
		}
		out = &ErrorTrigger{WorkflowID: t.ErrorWorkflowID, Pending: !t.HandledAt.Valid, Failure: t.Failure.String}
		if t.ErrorExecutionID.Valid {
			id := uuid.UUID(t.ErrorExecutionID.Bytes)
			out.ErrorExecutionID = &id
		}
		return nil
	})
	return out, err
}
