package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/blob"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/pkg/sdk"
)

// BlobGrace is how long a blob without references is kept: longer than a
// node may run between storing a blob and committing the items that use it.
const BlobGrace = 48 * time.Hour

// ErrNoBlobStore reports that binary data is not configured.
var ErrNoBlobStore = fmt.Errorf("store: no blob store configured (COCON_BLOB_DIR or COCON_BLOB_S3_BUCKET): %w", sdk.ErrUnsupported)

// ErrUnknownBlob reports items that reference blobs the tenant does not have.
var ErrUnknownBlob = errors.New("store: items reference unknown binary data")

// SetBlobs enables binary data with a blob backend.
func (s *Store) SetBlobs(b blob.Backend) { s.blobs = b }

// PutBlob stores binary data for a tenant. The data is committed to the
// backend while the blob's row is locked, so garbage collection cannot remove it
// meanwhile (ADR 0024).
func (s *Store) PutBlob(ctx context.Context, tenantID uuid.UUID, r io.Reader, meta sdk.BlobMeta) (sdk.BlobRef, error) {
	if s.blobs == nil {
		return sdk.BlobRef{}, ErrNoBlobStore
	}
	staged, err := s.blobs.Stage(r)
	if err != nil {
		return sdk.BlobRef{}, err
	}
	defer staged.Discard()
	err = s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		if err := q.UpsertBlob(ctx, sqlcgen.UpsertBlobParams{TenantID: tenantID, ID: staged.ID, Size: staged.Size, MimeType: optText(meta.MimeType)}); err != nil {
			return fmt.Errorf("store: upsert blob: %w", err)
		}
		return staged.Commit(ctx, tenantID)
	})
	if err != nil {
		return sdk.BlobRef{}, err
	}
	return sdk.BlobRef{ID: staged.ID, Size: staged.Size, MimeType: meta.MimeType, FileName: meta.FileName}, nil
}

// BlobInfo describes a stored blob.
type BlobInfo struct {
	ID       string
	Size     int64
	MimeType string
}

// OpenBlob opens a tenant's blob; ErrNotFound for unknown IDs and other
// tenants' blobs.
func (s *Store) OpenBlob(ctx context.Context, tenantID uuid.UUID, id string) (io.ReadCloser, BlobInfo, error) {
	if s.blobs == nil {
		return nil, BlobInfo{}, ErrNoBlobStore
	}
	var info BlobInfo
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		b, err := q.GetBlob(ctx, id)
		if err != nil {
			return notFound(err)
		}
		info = BlobInfo{ID: b.ID, Size: b.Size, MimeType: b.MimeType.String}
		return nil
	})
	if err != nil {
		return nil, BlobInfo{}, err
	}
	r, err := s.blobs.Open(ctx, tenantID, id)
	if errors.Is(err, blob.ErrNotFound) {
		return nil, BlobInfo{}, ErrNotFound
	}
	return r, info, err
}

// ExecutionBlob opens a blob that an execution's items reference.
func (s *Store) ExecutionBlob(ctx context.Context, tenantID, executionID uuid.UUID, id string) (io.ReadCloser, BlobInfo, error) {
	var ok bool
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		ok, err = q.HasBlobRef(ctx, sqlcgen.HasBlobRefParams{ExecutionID: executionID, BlobID: id})
		return err
	})
	if err != nil {
		return nil, BlobInfo{}, fmt.Errorf("store: blob ref: %w", err)
	}
	if !ok {
		return nil, BlobInfo{}, ErrNotFound
	}
	return s.OpenBlob(ctx, tenantID, id)
}

// CheckBlobs verifies that the tenant has every blob in ids.
func (s *Store) CheckBlobs(ctx context.Context, tenantID uuid.UUID, ids []string) error {
	ids = uniqueIDs(ids)
	if len(ids) == 0 {
		return nil
	}
	var n int64
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) (err error) {
		n, err = q.CountBlobs(ctx, ids)
		return err
	})
	if err != nil {
		return fmt.Errorf("store: check blobs: %w", err)
	}
	if int(n) != len(ids) {
		return ErrUnknownBlob
	}
	return nil
}

func uniqueIDs(ids []string) []string {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	return slices.Compact(ids)
}

// insertBlobRefs records that an execution's items use blobs.
func insertBlobRefs(ctx context.Context, q *sqlcgen.Queries, tenantID, executionID uuid.UUID, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if err := q.InsertBlobRefs(ctx, sqlcgen.InsertBlobRefsParams{ExecutionID: executionID, TenantID: tenantID, Ids: uniqueIDs(ids)}); err != nil {
		return fmt.Errorf("store: insert blob refs: %w", err)
	}
	return nil
}

// CollectBlobs deletes up to limit blobs that no execution references and
// that are older than age, row first (in a transaction that also removes
// the blob, so a concurrent PutBlob of the same content waits for it).
func (s *Store) CollectBlobs(ctx context.Context, age time.Duration, limit int) (int, error) {
	if s.blobs == nil {
		return 0, nil
	}
	rows, err := s.pool.Query(ctx, "SELECT tenant_id, blob_id FROM unreferenced_blobs($1, $2)", age, limit)
	if err != nil {
		return 0, fmt.Errorf("store: unreferenced blobs: %w", err)
	}
	type cand struct {
		tenant uuid.UUID
		id     string
	}
	var cands []cand
	var c cand
	if _, err := pgx.ForEachRow(rows, []any{&c.tenant, &c.id}, func() error { cands = append(cands, c); return nil }); err != nil {
		return 0, fmt.Errorf("store: unreferenced blobs: %w", err)
	}
	total := 0
	for _, c := range cands {
		err := s.InTenant(ctx, c.tenant, func(q *sqlcgen.Queries) error {
			n, err := q.DeleteUnreferencedBlob(ctx, sqlcgen.DeleteUnreferencedBlobParams{ID: c.id,
				Age: pgtype.Interval{Microseconds: age.Microseconds(), Valid: true}})
			if err != nil || n == 0 {
				return err
			}
			total++
			return s.blobs.Remove(ctx, c.tenant, c.id)
		})
		if err != nil {
			return total, fmt.Errorf("store: collect blob: %w", err)
		}
	}
	return total, nil
}
