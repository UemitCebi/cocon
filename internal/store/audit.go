package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/audit"
	"cocon.xebi.io/internal/store/sqlcgen"
)

var _ audit.Recorder = (*Store)(nil)

// BeginEvent writes an audit event before its action runs (ADR 0030).
func (s *Store) BeginEvent(ctx context.Context, b audit.Begin) error {
	targets, err := json.Marshal(nonNil(b.Targets))
	if err != nil {
		return err
	}
	return s.InTenant(ctx, b.TenantID, func(q *sqlcgen.Queries) error {
		err := q.InsertAuditEvent(ctx, sqlcgen.InsertAuditEventParams{ID: b.ID, TenantID: b.TenantID, ParentID: ptrUUID(b.ParentID),
			UserID: b.UserID, TokenID: b.TokenID, TokenKind: b.TokenKind, Capabilities: b.Capabilities, ProjectID: ptrUUID(b.ProjectID),
			Via: b.Via, Action: b.Action, Targets: targets})
		if err != nil {
			return fmt.Errorf("store: begin audit event: %w", err)
		}
		return nil
	})
}

// EndEvent completes an audit event with its outcome.
func (s *Store) EndEvent(ctx context.Context, e audit.End) error {
	targets, err := json.Marshal(nonNil(e.Targets))
	if err != nil {
		return err
	}
	return s.InTenant(ctx, e.TenantID, func(q *sqlcgen.Queries) error {
		n, err := q.FinishAuditEvent(ctx, sqlcgen.FinishAuditEventParams{ID: e.ID, ProjectID: ptrUUID(e.ProjectID), Targets: targets,
			RequestSha256: e.BodySHA256, RequestBytes: pgtype.Int8{Int64: e.BodyBytes, Valid: e.BodySHA256 != nil},
			Status:    pgtype.Int4{Int32: int32(e.Status), Valid: e.Status != 0}, //nolint:gosec // HTTP status codes
			ErrorCode: optText(e.ErrorCode), Error: optText(e.Error)})
		if err != nil {
			return fmt.Errorf("store: end audit event: %w", err)
		}
		if n == 0 {
			return fmt.Errorf("store: end audit event %s: %w", e.ID, ErrNotFound)
		}
		return nil
	})
}

// AuditEvent is a stored audit event.
type AuditEvent struct {
	ID            uuid.UUID         `json:"id"`
	ParentID      *uuid.UUID        `json:"parentId,omitempty"`
	CreatedAt     time.Time         `json:"createdAt"`
	FinishedAt    *time.Time        `json:"finishedAt,omitempty"`
	UserID        uuid.UUID         `json:"userId"`
	TokenID       uuid.UUID         `json:"tokenId"`
	TokenKind     string            `json:"tokenKind"`
	Capabilities  []string          `json:"capabilities,omitempty"`
	ProjectID     *uuid.UUID        `json:"projectId,omitempty"`
	Via           string            `json:"via"`
	Action        string            `json:"action"`
	Targets       map[string]string `json:"targets"`
	RequestSHA256 string            `json:"requestSha256,omitempty"`
	RequestBytes  *int64            `json:"requestBytes,omitempty"`
	Status        *int              `json:"status,omitempty"`
	ErrorCode     string            `json:"errorCode,omitempty"`
	Error         string            `json:"error,omitempty"`
}

// AuditFilter selects audit events; zero fields do not filter.
type AuditFilter struct {
	ProjectID, UserID, TokenID *uuid.UUID
	Via                        string
	Since, Until               *time.Time
	// Before is the last event of the previous page.
	Before *uuid.UUID
	Limit  int
}

// AuditEvents lists a tenant's audit events, newest first.
func (s *Store) AuditEvents(ctx context.Context, tenantID uuid.UUID, f AuditFilter) ([]AuditEvent, error) {
	var rows []sqlcgen.AuditEvent
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		rows, err = q.ListAuditEvents(ctx, sqlcgen.ListAuditEventsParams{Limit: int32(f.Limit), //nolint:gosec // bounded by the API
			ProjectID: ptrUUID(f.ProjectID), UserID: ptrUUID(f.UserID), TokenID: ptrUUID(f.TokenID), Via: optText(f.Via),
			Since: optTimestamp(f.Since), Until: optTimestamp(f.Until), Before: ptrUUID(f.Before)})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("store: list audit events: %w", err)
	}
	out := make([]AuditEvent, len(rows))
	for i, r := range rows {
		e := AuditEvent{ID: r.ID, CreatedAt: r.CreatedAt, UserID: r.UserID, TokenID: r.TokenID, TokenKind: r.TokenKind,
			Capabilities: r.Capabilities, Via: r.Via, Action: r.Action, ErrorCode: r.ErrorCode.String, Error: r.Error.String,
			Targets: map[string]string{}}
		if r.ParentID.Valid {
			id := uuid.UUID(r.ParentID.Bytes)
			e.ParentID = &id
		}
		if r.ProjectID.Valid {
			id := uuid.UUID(r.ProjectID.Bytes)
			e.ProjectID = &id
		}
		if r.FinishedAt.Valid {
			e.FinishedAt = &r.FinishedAt.Time
		}
		if r.RequestSha256 != nil {
			e.RequestSHA256 = fmt.Sprintf("%x", r.RequestSha256)
		}
		if r.RequestBytes.Valid {
			e.RequestBytes = &r.RequestBytes.Int64
		}
		if r.Status.Valid {
			st := int(r.Status.Int32)
			e.Status = &st
		}
		_ = json.Unmarshal(r.Targets, &e.Targets)
		out[i] = e
	}
	return out, nil
}

// PruneAudit deletes up to limit audit events older than their tenant's
// audit retention and returns how many.
func (s *Store) PruneAudit(ctx context.Context, limit int) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx, "SELECT prune_audit_events($1)", limit).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: prune audit events: %w", err)
	}
	return n, nil
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func ptrUUID(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *id, Valid: true}
}

func optTimestamp(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}
