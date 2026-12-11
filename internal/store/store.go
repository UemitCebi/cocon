// Package store provides Postgres access: connection pool, tenant-scoped
// transactions (ADR 0004) and migrations.
package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/UemitCebi/cocon/internal/store/sqlcgen"
)

// Store wraps the application connection pool.
type Store struct {
	pool *pgxpool.Pool
}

// Open connects to Postgres and verifies the connection.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("store: open pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	return &Store{pool: pool}, nil
}

// Close releases all connections.
func (s *Store) Close() { s.pool.Close() }

// Ping checks database reachability (readiness probe).
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Admin runs fn in a transaction without tenant context, for
// installation-level tables (e.g. tenants). Tenant-scoped tables return no
// rows here because RLS matches nothing without app.tenant_id.
func (s *Store) Admin(ctx context.Context, fn func(q *sqlcgen.Queries) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return fn(sqlcgen.New(tx))
	})
}

// InTenant runs fn in a transaction scoped to tenantID. Every query on a
// tenant-scoped table inside fn is filtered by row-level security.
func (s *Store) InTenant(ctx context.Context, tenantID uuid.UUID, fn func(q *sqlcgen.Queries) error) error {
	if tenantID == uuid.Nil {
		return errors.New("store: InTenant requires a tenant id")
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenantID.String()); err != nil {
			return fmt.Errorf("store: set tenant: %w", err)
		}
		return fn(sqlcgen.New(tx))
	})
}
