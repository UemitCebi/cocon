package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/store/sqlcgen"
)

// PruneGrace is how long finished executions keep their item payloads
// under saveData errorsOnly or none, so webhook answers and waiting parent
// runs can still read them (ADR 0024).
const PruneGrace = time.Hour

// ErrDataPruned reports an execution whose item payloads were removed.
var ErrDataPruned = errors.New("store: the execution's data was pruned")

// candidates lists (tenant, execution) pairs from a definer function,
// grouped by tenant.
func (s *Store) candidates(ctx context.Context, sql string, args ...any) (map[uuid.UUID][]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	byTenant := map[uuid.UUID][]uuid.UUID{}
	var tenant, id uuid.UUID
	_, err = pgx.ForEachRow(rows, []any{&tenant, &id}, func() error {
		byTenant[tenant] = append(byTenant[tenant], id)
		return nil
	})
	return byTenant, err
}

// PruneData removes the item payloads (outputs, node state, webhook
// answers) of up to limit finished executions that saveData or the tenant's
// data retention no longer keeps. Statuses, counts and errors stay; the
// execution gets data_pruned_at. It returns the number pruned.
func (s *Store) PruneData(ctx context.Context, grace time.Duration, limit int) (int, error) {
	due, err := s.candidates(ctx, "SELECT tenant_id, execution_id FROM prunable_executions($1, $2)", grace, limit)
	if err != nil {
		return 0, fmt.Errorf("store: prunable executions: %w", err)
	}
	total := 0
	for tenant, ids := range due {
		err := s.InTenant(ctx, tenant, func(q *sqlcgen.Queries) error {
			if err := q.PruneOutputs(ctx, ids); err != nil {
				return err
			}
			if err := q.PruneRunState(ctx, ids); err != nil {
				return err
			}
			if err := q.DeleteResponses(ctx, ids); err != nil {
				return err
			}
			if err := q.DeleteBlobRefs(ctx, ids); err != nil { // the blobs become collectable
				return err
			}
			n, err := q.MarkPruned(ctx, ids)
			total += int(n)
			return err
		})
		if err != nil {
			return total, fmt.Errorf("store: prune tenant %s: %w", tenant, err)
		}
	}
	return total, nil
}

// DeleteExpired deletes up to limit finished executions older than their
// tenant's execution retention, with their runs and outputs. It returns
// the number deleted.
func (s *Store) DeleteExpired(ctx context.Context, limit int) (int, error) {
	due, err := s.candidates(ctx, "SELECT tenant_id, execution_id FROM expired_executions($1)", limit)
	if err != nil {
		return 0, fmt.Errorf("store: expired executions: %w", err)
	}
	total := 0
	for tenant, ids := range due {
		err := s.InTenant(ctx, tenant, func(q *sqlcgen.Queries) error {
			n, err := q.DeleteExecutions(ctx, ids)
			total += int(n)
			return err
		})
		if err != nil {
			return total, fmt.Errorf("store: delete executions of tenant %s: %w", tenant, err)
		}
	}
	return total, nil
}

// Retention is a tenant's retention policy; nil keeps forever.
type Retention struct {
	DataDays      *int `json:"dataRetentionDays"`
	ExecutionDays *int `json:"executionRetentionDays"`
	AuditDays     *int `json:"auditRetentionDays"`
}

func retentionOf(t sqlcgen.Tenant) Retention {
	var r Retention
	if t.DataRetentionDays.Valid {
		d := int(t.DataRetentionDays.Int32)
		r.DataDays = &d
	}
	if t.ExecutionRetentionDays.Valid {
		d := int(t.ExecutionRetentionDays.Int32)
		r.ExecutionDays = &d
	}
	if t.AuditRetentionDays.Valid {
		d := int(t.AuditRetentionDays.Int32)
		r.AuditDays = &d
	}
	return r
}

func optInt4(v *int) pgtype.Int4 {
	if v == nil {
		return pgtype.Int4{}
	}
	return pgtype.Int4{Int32: int32(*v), Valid: true} //nolint:gosec // validated by the API (1..36500)
}

// TenantSettings is a tenant with its retention policy.
type TenantSettings struct {
	ID        uuid.UUID `json:"id"`
	Slug      string    `json:"slug"`
	Name      string    `json:"name"`
	Retention Retention `json:"retention"`
}

// Tenant returns a tenant's settings.
func (s *Store) Tenant(ctx context.Context, tenantID uuid.UUID) (TenantSettings, error) {
	var out TenantSettings
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		t, err := q.GetTenant(ctx, tenantID)
		if err != nil {
			return notFound(err)
		}
		out = TenantSettings{ID: t.ID, Slug: t.Slug, Name: t.Name, Retention: retentionOf(t)}
		return nil
	})
	return out, err
}

// SetRetention replaces a tenant's retention policy.
func (s *Store) SetRetention(ctx context.Context, tenantID uuid.UUID, r Retention) (TenantSettings, error) {
	var out TenantSettings
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		t, err := q.SetRetention(ctx, sqlcgen.SetRetentionParams{ID: tenantID, DataDays: optInt4(r.DataDays), ExecutionDays: optInt4(r.ExecutionDays), AuditDays: optInt4(r.AuditDays)})
		if err != nil {
			return notFound(err)
		}
		out = TenantSettings{ID: t.ID, Slug: t.Slug, Name: t.Name, Retention: retentionOf(t)}
		return nil
	})
	return out, err
}
