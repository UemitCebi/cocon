// Package store provides Postgres access: connection pool, tenant-scoped
// transactions (ADR 0004) and migrations.
package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"cocon.xebi.io/internal/blob"
	"cocon.xebi.io/internal/store/sqlcgen"
)

// Store wraps the application connection pool.
type Store struct {
	pool  *pgxpool.Pool
	blobs blob.Backend // nil: binary data disabled
	// offloadAbove: outputs larger than this are stored as blobs (0: never).
	offloadAbove int
}

// Option configures Open.
type Option func(*pgxpool.Config)

// WithMaxConns sets the pool size. Without it pgx uses max(4, CPUs), which is
// too small for a worker with many slots on a small machine.
func WithMaxConns(n int32) Option {
	return func(c *pgxpool.Config) {
		if n > 0 {
			c.MaxConns = n
		}
	}
}

// Open connects to Postgres and verifies the connection.
func Open(ctx context.Context, databaseURL string, opts ...Option) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("store: parse database URL: %w", err)
	}
	for _, o := range opts {
		o(cfg)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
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
	// The tenant is set by the BEGIN statement itself (one round trip
	// instead of two). The value is a formatted UUID, so it cannot inject SQL.
	opts := pgx.TxOptions{BeginQuery: "BEGIN; SELECT set_config('app.tenant_id', '" + tenantID.String() + "', true)"}
	return pgx.BeginTxFunc(ctx, s.pool, opts, func(tx pgx.Tx) error {
		return fn(sqlcgen.New(tx))
	})
}

// ErrSchemaOutdated reports a database that lacks migrations this binary needs.
var ErrSchemaOutdated = errors.New("store: database schema is out of date (run `cocon migrate up`)")

// requiredFunctions are the newest database objects the code calls; their
// presence shows that the schema is new enough. Update with each migration
// that changes a function signature.
var requiredFunctions = []string{"claim_node_runs(text, int, interval, int, uuid)", "authenticate_token(bytea)", "queue_stats()", "resolve_webhook(text, text, text)", "due_schedules(int)", "due_waits(int)", "resume_tenant(uuid, text)", "due_error_triggers(int)", "prunable_executions(interval, int)", "expired_executions(int)", "unreferenced_blobs(interval, int)", "prune_audit_events(int)", "prune_approvals(int)", "prune_seen_keys(int)", "abandon_traces(int)", "due_regression_notices(int)"}

// requiredColumns ("table.column") are the newest columns the queries use, for
// migrations that add columns only.
var requiredColumns = []string{"executions.traceparent", "node_run_outputs.schema", "workflow_versions.content", "workflows.active", "executions.data_pruned_at"}

// ErrRoleBypassesRLS reports that the application's database role is a
// superuser or has BYPASSRLS, which would switch off tenant isolation.
var ErrRoleBypassesRLS = errors.New("store: the database role bypasses row-level security; connect as cocon_app (COCON_DATABASE_URL), never as a superuser or the owner")

// CheckRoles inspects the database roles (ADR 0004, ADR 0047). It fails when
// the connected role is a superuser or has BYPASSRLS, and returns warnings
// for the function owner roles that still have BYPASSRLS from installations
// created before ADR 0047 (harmless, but no longer needed).
func (s *Store) CheckRoles(ctx context.Context) (warnings []string, err error) {
	var bypass bool
	if err := s.pool.QueryRow(ctx, `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&bypass); err != nil {
		return nil, fmt.Errorf("store: check roles: %w", err)
	}
	if bypass {
		return nil, ErrRoleBypassesRLS
	}
	rows, err := s.pool.Query(ctx, `SELECT rolname FROM pg_roles WHERE rolname IN ('cocon_queue', 'cocon_auth') AND rolbypassrls ORDER BY rolname`)
	if err != nil {
		return nil, fmt.Errorf("store: check roles: %w", err)
	}
	legacy, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("store: check roles: %w", err)
	}
	for _, r := range legacy {
		warnings = append(warnings, fmt.Sprintf("role %s still has BYPASSRLS; it is no longer needed (ADR 0047): run ALTER ROLE %s NOBYPASSRLS as a superuser", r, r))
	}
	return warnings, nil
}

// CheckSchema returns ErrSchemaOutdated when migrations are missing, so
// processes fail at startup instead of logging errors on every claim.
func (s *Store) CheckSchema(ctx context.Context) error {
	for _, fn := range requiredFunctions {
		var ok bool
		if err := s.pool.QueryRow(ctx, "SELECT to_regprocedure($1) IS NOT NULL", fn).Scan(&ok); err != nil {
			return fmt.Errorf("store: check schema: %w", err)
		}
		if !ok {
			return fmt.Errorf("%w: missing %s", ErrSchemaOutdated, fn)
		}
	}
	for _, col := range requiredColumns {
		table, column, _ := strings.Cut(col, ".")
		var ok bool
		err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2)`, table, column).Scan(&ok)
		if err != nil {
			return fmt.Errorf("store: check schema: %w", err)
		}
		if !ok {
			return fmt.Errorf("%w: missing column %s", ErrSchemaOutdated, col)
		}
	}
	return nil
}

// UnprotectedTenantTables lists tables with a tenant_id column that lack
// enabled and forced row-level security. It must be empty; tests check it so
// a migration cannot add a tenant-scoped table without RLS (ADR 0004).
func (s *Store) UnprotectedTenantTables(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.relname::text
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind = 'r'
		  AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'tenant_id' AND NOT a.attisdropped)
		  AND NOT (c.relrowsecurity AND c.relforcerowsecurity)
		ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("store: list tables: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
