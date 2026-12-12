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
}

// ErrTokenNotFound reports an unknown, revoked or expired token, or a disabled user.
var ErrTokenNotFound = errors.New("store: token not found")

// AuthenticateToken resolves a token hash across tenants through the
// SECURITY DEFINER function authenticate_token (ADR 0019).
func (s *Store) AuthenticateToken(ctx context.Context, hash []byte) (TokenOwner, error) {
	var o TokenOwner
	err := s.pool.QueryRow(ctx,
		`SELECT token_id, tenant_id, user_id, kind, tenant_role FROM authenticate_token($1)`, hash,
	).Scan(&o.TokenID, &o.TenantID, &o.UserID, &o.Kind, &o.TenantRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return TokenOwner{}, ErrTokenNotFound
	}
	if err != nil {
		return TokenOwner{}, fmt.Errorf("store: authenticate token: %w", err)
	}
	return o, nil
}
