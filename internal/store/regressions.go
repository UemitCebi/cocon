package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/audit"
	"cocon.xebi.io/internal/store/sqlcgen"
)

// flagRegression flags the workflow of a failed execution as regressed when
// it does an agent task and the failure reaches its threshold (ADR 0045
// step 4). It runs in the transaction that finished the execution and also
// writes the audit event and, if the project has a notification workflow,
// its outbox row.
func flagRegression(ctx context.Context, q *sqlcgen.Queries, exec ExecutionRef) error {
	w, err := q.LockForRegression(ctx, exec.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: lock workflow for its regression flag: %w", err)
	}
	failures := int32(1)
	if w.RegressedAfter > 1 {
		failures, err = q.FailuresInARow(ctx, sqlcgen.FailuresInARowParams{WorkflowID: w.ID, VersionID: w.VersionID, Since: w.RegressionSince, MaxRows: w.RegressedAfter})
		if err != nil {
			return fmt.Errorf("store: count failures in a row: %w", err)
		}
		if failures < w.RegressedAfter {
			return nil
		}
	}
	if err := q.FlagRegressed(ctx, sqlcgen.FlagRegressedParams{ID: w.ID, RegressedExecutionID: pgUUID(exec.ID), RegressedFailures: failures}); err != nil {
		return fmt.Errorf("store: flag regression: %w", err)
	}
	targets, err := json.Marshal(map[string]string{"workflowId": w.ID.String(), "executionId": exec.ID.String(), "versionId": w.VersionID,
		"task": w.Task, "failures": strconv.Itoa(int(failures))})
	if err != nil {
		return err
	}
	id := uuid.Must(uuid.NewV7())
	if err := q.InsertAuditEvent(ctx, sqlcgen.InsertAuditEventParams{ID: id, TenantID: exec.TenantID, TokenKind: audit.TokenKindSystem,
		ProjectID: pgUUID(w.ProjectID), Via: audit.ViaEngine, Action: audit.ActionRegressed, Targets: targets}); err != nil {
		return fmt.Errorf("store: audit regression: %w", err)
	}
	if _, err := q.FinishAuditEvent(ctx, sqlcgen.FinishAuditEventParams{ID: id, Targets: targets}); err != nil {
		return fmt.Errorf("store: audit regression: %w", err)
	}
	if w.NotifyWorkflowID.Valid {
		if err := q.QueueRegressionNotice(ctx, sqlcgen.QueueRegressionNoticeParams{ExecutionID: exec.ID, TenantID: exec.TenantID,
			NotifyWorkflowID: w.NotifyWorkflowID.Bytes, Task: w.Task, Failures: failures}); err != nil {
			return fmt.Errorf("store: queue regression notice: %w", err)
		}
	}
	return nil
}

// ClearRegression removes a workflow's regression flag; runs that started
// before do not count any more. It reports whether there was a flag.
func (s *Store) ClearRegression(ctx context.Context, tenantID, workflowID uuid.UUID) (bool, error) {
	var n int64
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		n, err = q.ClearRegression(ctx, workflowID)
		return err
	})
	return n > 0, err
}

// SetNotifyWorkflow sets the workflow a project is notified with; nil: none.
func (s *Store) SetNotifyWorkflow(ctx context.Context, tenantID, projectID uuid.UUID, workflowID *uuid.UUID) (sqlcgen.Project, error) {
	var p sqlcgen.Project
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		p, err = q.SetProjectNotifyWorkflow(ctx, sqlcgen.SetProjectNotifyWorkflowParams{ID: projectID, NotifyWorkflowID: ptrUUID(workflowID)})
		return err
	})
	return p, notFound(err)
}

// DueRegressionNotice is a regression whose notification workflow has not
// been started yet.
type DueRegressionNotice struct {
	TenantID    uuid.UUID
	ExecutionID uuid.UUID
}

// DueRegressionNotices lists pending notices across tenants, oldest first.
func (s *Store) DueRegressionNotices(ctx context.Context, limit int) ([]DueRegressionNotice, error) {
	rows, err := s.pool.Query(ctx, "SELECT tenant_id, execution_id FROM due_regression_notices($1)", limit)
	if err != nil {
		return nil, fmt.Errorf("store: due regression notices: %w", err)
	}
	due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[DueRegressionNotice])
	if err != nil {
		return nil, fmt.Errorf("store: due regression notices: %w", err)
	}
	return due, nil
}

// RegressionFiring is what the caller needs to build the execution of the
// notification workflow.
type RegressionFiring struct {
	WorkflowID  uuid.UUID // the notification workflow
	VersionID   string    // its published version
	Task        string
	Failures    int
	WorkflowKey string // the regressed workflow's key; may be empty
	Failed      FailedExecution
}

// ErrNotifyWorkflow reports a notification workflow that cannot be started.
// The reason is recorded on the notice, which is not retried.
var ErrNotifyWorkflow = errors.New("store: notification workflow cannot be started")

// FireRegressionNotice claims a pending notice (FOR UPDATE SKIP LOCKED) and
// starts the notification workflow with the params build returns, in one
// transaction. Its results are those of FireErrorTrigger, with
// ErrNotifyWorkflow.
func (s *Store) FireRegressionNotice(ctx context.Context, d DueRegressionNotice, build func(RegressionFiring) (StartParams, error), plan PlanFunc) (uuid.UUID, error) {
	var started uuid.UUID
	var failure error
	err := s.InTenant(ctx, d.TenantID, func(q *sqlcgen.Queries) error {
		n, err := q.LockRegressionNotice(ctx, d.ExecutionID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: lock regression notice: %w", err)
		}
		fail := func(format string, args ...any) error {
			failure = fmt.Errorf("%w: "+format, append([]any{ErrNotifyWorkflow}, args...)...)
			return q.RegressionNoticeHandled(ctx, sqlcgen.RegressionNoticeHandledParams{ExecutionID: n.ExecutionID,
				Failure: pgtype.Text{String: failure.Error(), Valid: true}})
		}
		src, failed, err := failedExecution(ctx, q, n.ExecutionID)
		if err != nil {
			return err
		}
		target, err := q.GetWorkflow(ctx, n.NotifyWorkflowID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return fail("workflow %s not found", n.NotifyWorkflowID)
		case err != nil:
			return fmt.Errorf("store: load notification workflow: %w", err)
		case !target.PublishedVersionID.Valid:
			return fail("workflow %s is not published", n.NotifyWorkflowID)
		}
		p, err := build(RegressionFiring{WorkflowID: target.ID, VersionID: target.PublishedVersionID.String, Task: n.Task,
			Failures: int(n.Failures), WorkflowKey: src.Key.String, Failed: failed})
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
		return q.RegressionNoticeHandled(ctx, sqlcgen.RegressionNoticeHandledParams{ExecutionID: n.ExecutionID, NotifyExecutionID: pgUUID(p.ExecutionID)})
	})
	if err != nil {
		return uuid.Nil, err
	}
	return started, failure
}
