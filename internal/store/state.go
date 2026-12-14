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
	"cocon.xebi.io/internal/wfstate"
)

// Error codes of executions whose state could not be saved (ADR 0032).
const (
	CodeStateConflict = "state_conflict"
	CodeStateTooLarge = "state_too_large"
)

// WorkflowState is a workflow's saved state.
type WorkflowState struct {
	State   json.RawMessage
	Version int64 // 0: never saved
	// UpdatedAt is zero when the state was never saved.
	UpdatedAt time.Time
	// ExecutionID saved it; nil when a person set it.
	ExecutionID *uuid.UUID
	UpdatedBy   *uuid.UUID
}

// readState returns the workflow's state and version ({} and 0 if none).
func readState(ctx context.Context, q *sqlcgen.Queries, workflowID uuid.UUID) (json.RawMessage, int64, error) {
	row, err := q.GetWorkflowState(ctx, workflowID)
	if errors.Is(err, pgx.ErrNoRows) {
		return json.RawMessage(`{}`), 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("store: read workflow state: %w", err)
	}
	return row.State, row.Version, nil
}

// WorkflowState returns a workflow's state ({} and version 0 if never saved).
func (s *Store) WorkflowState(ctx context.Context, tenantID, workflowID uuid.UUID) (WorkflowState, error) {
	var ws WorkflowState
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		row, err := q.GetWorkflowState(ctx, workflowID)
		if errors.Is(err, pgx.ErrNoRows) {
			ws.State = json.RawMessage(`{}`)
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: read workflow state: %w", err)
		}
		ws = WorkflowState{State: row.State, Version: row.Version, UpdatedAt: row.UpdatedAt,
			ExecutionID: uuidPtr(row.ExecutionID), UpdatedBy: uuidPtr(row.UpdatedBy)}
		return nil
	})
	return ws, err
}

// PutWorkflowState replaces a workflow's state on behalf of a person. The
// state must pass wfstate.Check. Executions that read the previous version
// fail with state_conflict if they try to save.
func (s *Store) PutWorkflowState(ctx context.Context, tenantID, workflowID, userID uuid.UUID, state map[string]any) (WorkflowState, error) {
	b, err := wfstate.Check(state)
	if err != nil {
		return WorkflowState{}, &stateInvalidError{err}
	}
	var ws WorkflowState
	err = s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		row, err := q.PutWorkflowState(ctx, sqlcgen.PutWorkflowStateParams{WorkflowID: workflowID, TenantID: tenantID, State: b, UpdatedBy: pgUUID(userID)})
		if err != nil {
			return fmt.Errorf("store: put workflow state: %w", err)
		}
		ws = WorkflowState{State: b, Version: row.Version, UpdatedAt: row.UpdatedAt, UpdatedBy: &userID}
		return nil
	})
	return ws, err
}

// commitState saves the staged state changes of an execution that
// succeeded (ADR 0032). It returns a non-nil error item when the execution
// must fail instead: state_conflict or state_too_large. Test executions
// record the result but never save it.
func commitState(ctx context.Context, q *sqlcgen.Queries, executionID uuid.UUID) (json.RawMessage, error) {
	rows, err := q.ExecutionStateWrites(ctx, executionID)
	if err != nil {
		return nil, fmt.Errorf("store: load state writes: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	info, err := q.GetExecutionStateInfo(ctx, executionID)
	if err != nil {
		return nil, fmt.Errorf("store: load execution state: %w", err)
	}
	var state map[string]any
	if err := json.Unmarshal(info.State, &state); err != nil {
		return nil, fmt.Errorf("store: decode execution state: %w", err)
	}
	if state == nil {
		state = map[string]any{}
	}
	for _, raw := range rows {
		var writes map[string]any
		if err := json.Unmarshal(raw, &writes); err != nil {
			return nil, fmt.Errorf("store: decode state writes: %w", err)
		}
		wfstate.Apply(state, writes)
	}
	merged, err := wfstate.Check(state)
	if err != nil {
		return stateError(CodeStateTooLarge, err.Error()), nil
	}
	if info.Mode != "test" {
		var n int64
		if info.StateVersion == 0 {
			n, err = q.InsertWorkflowState(ctx, sqlcgen.InsertWorkflowStateParams{WorkflowID: info.WorkflowID, TenantID: info.TenantID,
				State: merged, ExecutionID: pgUUID(executionID)})
		} else {
			n, err = q.UpdateWorkflowState(ctx, sqlcgen.UpdateWorkflowStateParams{WorkflowID: info.WorkflowID, State: merged,
				Version: info.StateVersion, ExecutionID: pgUUID(executionID)})
		}
		if err != nil {
			return nil, fmt.Errorf("store: save workflow state: %w", err)
		}
		if n == 0 {
			return stateError(CodeStateConflict, "the workflow state changed while this execution ran; its state changes were not saved"), nil
		}
	}
	if err := q.SetExecutionStateAfter(ctx, sqlcgen.SetExecutionStateAfterParams{ID: executionID, StateAfter: merged}); err != nil {
		return nil, fmt.Errorf("store: record state: %w", err)
	}
	return nil, nil
}

func stateError(code, msg string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"code": code, "message": msg, "retryable": false})
	return b
}

func uuidPtr(u pgtype.UUID) *uuid.UUID {
	if !u.Valid {
		return nil
	}
	id := uuid.UUID(u.Bytes)
	return &id
}

// stateInvalidError reports a state that breaks the limits.
type stateInvalidError struct{ err error }

func (e *stateInvalidError) Error() string { return e.err.Error() }
func (e *stateInvalidError) Unwrap() error { return e.err }

// IsStateInvalid reports whether err is an invalid state given to
// PutWorkflowState.
func IsStateInvalid(err error) bool {
	var e *stateInvalidError
	return errors.As(err, &e)
}
