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

// wakeParent is called in the transaction that finished a child execution
// (ADR 0024). It locks the waiting parent run's row (never the parent
// execution) and makes the run due once no sibling is live; the scheduler
// then wakes it with resume reason "children".
func wakeParent(ctx context.Context, q *sqlcgen.Queries, childID uuid.UUID) error {
	parent, err := q.ParentRunOf(ctx, childID)
	if err != nil {
		return fmt.Errorf("store: parent run: %w", err)
	}
	if !parent.Valid {
		return nil
	}
	if _, err := q.LockWaitingRun(ctx, parent.Bytes); errors.Is(err, pgx.ErrNoRows) {
		return nil // the parent no longer waits (cancelled)
	} else if err != nil {
		return fmt.Errorf("store: lock parent run: %w", err)
	}
	if _, err := q.WakeParentRun(ctx, parent.Bytes); err != nil { // a new statement: sees siblings that finished meanwhile
		return fmt.Errorf("store: wake parent run: %w", err)
	}
	return nil
}

// ChildResult is the outcome of one child execution of a run.
type ChildResult struct {
	ExecutionID uuid.UUID
	Status      string
	Items       json.RawMessage // the last node's main output (may be nil)
	Error       json.RawMessage // failed children: the execution's or the failed node's error
}

// ChildResults returns the children of a node run in start order.
func (s *Store) ChildResults(ctx context.Context, tenantID, runID uuid.UUID) ([]ChildResult, error) {
	var out []ChildResult
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		rows, err := q.ChildExecutions(ctx, pgtype.UUID{Bytes: runID, Valid: true})
		if err != nil {
			return fmt.Errorf("store: child executions: %w", err)
		}
		for _, r := range rows {
			c := ChildResult{ExecutionID: r.ID, Status: r.Status, Error: r.Error}
			o, err := q.LastMainOutput(ctx, r.ID)
			switch {
			case err == nil:
				if c.Items, err = s.outputItems(ctx, tenantID, o.Items, o.ItemsBlob); err != nil {
					return err
				}
			case !errors.Is(err, pgx.ErrNoRows):
				return fmt.Errorf("store: child output: %w", err)
			}
			if c.Status == "failed" && c.Error == nil {
				last, err := q.LastFailedNode(ctx, r.ID)
				switch {
				case err == nil:
					c.Error = last.Error
				case !errors.Is(err, pgx.ErrNoRows):
					return fmt.Errorf("store: child error: %w", err)
				}
			}
			out = append(out, c)
		}
		return nil
	})
	return out, err
}

// LiveChildren returns the running or waiting children of an execution.
func (s *Store) LiveChildren(ctx context.Context, tenantID, executionID uuid.UUID) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		var err error
		ids, err = q.LiveChildren(ctx, pgtype.UUID{Bytes: executionID, Valid: true})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("store: live children: %w", err)
	}
	return ids, nil
}
