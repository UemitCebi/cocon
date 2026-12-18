package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// TokenOwner is what authenticate_token returns for a valid token.
type TokenOwner struct {
	TokenID    uuid.UUID
	TenantID   uuid.UUID
	UserID     uuid.UUID
	Kind       string
	TenantRole string
	// Agent tokens (ADR 0029): the project, capabilities and invocable
	// workflows (empty: all).
	ProjectID    *uuid.UUID
	Capabilities []string
	Workflows    []uuid.UUID
	// The node types and credential names of the act capability (ADR 0045).
	ActTypes       []string
	ActCredentials []string
}

// ErrTokenNotFound reports an unknown, revoked or expired token, or a disabled user.
var ErrTokenNotFound = errors.New("store: token not found")

// AuthenticateToken resolves a token hash across tenants through the
// SECURITY DEFINER function authenticate_token (ADR 0019).
func (s *Store) AuthenticateToken(ctx context.Context, hash []byte) (TokenOwner, error) {
	var o TokenOwner
	err := s.pool.QueryRow(ctx,
		`SELECT token_id, tenant_id, user_id, kind, tenant_role, project_id, capabilities, workflows, act_types, act_credentials
		 FROM authenticate_token($1)`, hash,
	).Scan(&o.TokenID, &o.TenantID, &o.UserID, &o.Kind, &o.TenantRole, &o.ProjectID, &o.Capabilities, &o.Workflows, &o.ActTypes, &o.ActCredentials)
	if errors.Is(err, pgx.ErrNoRows) {
		return TokenOwner{}, ErrTokenNotFound
	}
	if err != nil {
		return TokenOwner{}, fmt.Errorf("store: authenticate token: %w", err)
	}
	return o, nil
}
