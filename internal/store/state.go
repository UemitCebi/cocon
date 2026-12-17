package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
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

// commitState saves the staged state changes and seen keys of an
// execution that succeeded (ADR 0032, ADR 0040). It returns a non-nil error
// item when the execution must fail instead: state_conflict or
// state_too_large; then nothing is saved. Test executions record the
// resulting state but save neither.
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
	seen := wfstate.SeenWrites{}
	hasState := false
	for _, raw := range rows {
		writes, sw, err := wfstate.SplitWrites(raw)
		if err != nil {
			return nil, fmt.Errorf("store: %w", err)
		}
		hasState = hasState || len(writes) > 0
		wfstate.Apply(state, writes)
		seen.Merge(sw)
	}
	if hasState {
		if stateErr, err := saveState(ctx, q, executionID, info, state); stateErr != nil || err != nil {
			return stateErr, err
		}
	}
	if info.Mode == "test" {
		return nil, nil
	}
	for _, scope := range slices.Sorted(maps.Keys(seen)) {
		sc := seen[scope]
		hashes := make([][]byte, 0, len(sc.Keys))
		for _, k := range sc.Keys {
			h, err := hex.DecodeString(k)
			if err != nil || len(h) != sha256.Size {
				return nil, fmt.Errorf("store: invalid seen key hash %q", k)
			}
			hashes = append(hashes, h)
		}
		if err := q.InsertSeenKeys(ctx, sqlcgen.InsertSeenKeysParams{WorkflowID: info.WorkflowID, TenantID: info.TenantID,
			Scope: scope, TtlDays: int32(sc.TTLDays), Hashes: hashes}); err != nil { //nolint:gosec // bounded by wfstate.MaxTTLDays
			return nil, fmt.Errorf("store: save seen keys: %w", err)
		}
	}
	return nil, nil
}

// saveState checks the merged state and saves it by compare-and-set
// (except for tests), then records it as the execution's state_after.
func saveState(ctx context.Context, q *sqlcgen.Queries, executionID uuid.UUID, info sqlcgen.GetExecutionStateInfoRow, state map[string]any) (json.RawMessage, error) {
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

// SeenKeys returns which of the hex hashes a workflow has seen in scope
// (not expired; ADR 0040).
func (s *Store) SeenKeys(ctx context.Context, tenantID, workflowID uuid.UUID, scope string, hashes []string) (map[string]bool, error) {
	seen := map[string]bool{}
	if len(hashes) == 0 {
		return seen, nil
	}
	raw := make([][]byte, 0, len(hashes))
	for _, h := range hashes {
		b, err := hex.DecodeString(h)
		if err != nil {
			return nil, fmt.Errorf("store: invalid key hash %q", h)
		}
		raw = append(raw, b)
	}
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		found, err := q.SeenKeys(ctx, sqlcgen.SeenKeysParams{WorkflowID: workflowID, Scope: scope, Hashes: raw})
		if err != nil {
			return fmt.Errorf("store: seen keys: %w", err)
		}
		for _, b := range found {
			seen[hex.EncodeToString(b)] = true
		}
		return nil
	})
	return seen, err
}

// PruneSeenKeys deletes up to limit expired seen keys across tenants.
func (s *Store) PruneSeenKeys(ctx context.Context, limit int) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx, "SELECT prune_seen_keys($1)", limit).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: prune seen keys: %w", err)
	}
	return n, nil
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
