package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/pkg/sdk"
)

// DefaultOffloadThreshold is the output size above which items are stored
// as a blob instead of inline (ADR 0024).
const DefaultOffloadThreshold = 1 << 20

// SetOffloadThreshold sets the output size in bytes above which items are
// stored in the blob store (0: never). It needs SetBlobs.
func (s *Store) SetOffloadThreshold(n int) { s.offloadAbove = n }

// offload stores outputs above the threshold as blobs, before the commit
// transaction: Output.Blob is set and the blob IDs are returned for the
// execution's refs. A blob whose transaction then fails has no refs and is
// collected later.
func (s *Store) offload(ctx context.Context, tenantID uuid.UUID, outputs []Output) ([]string, error) {
	if s.blobs == nil || s.offloadAbove <= 0 {
		return nil, nil
	}
	var ids []string
	for i := range outputs {
		if len(outputs[i].Items) <= s.offloadAbove {
			continue
		}
		ref, err := s.PutBlob(ctx, tenantID, bytes.NewReader(outputs[i].Items), sdk.BlobMeta{MimeType: "application/json"})
		if err != nil {
			return nil, fmt.Errorf("store: offload output %q: %w", outputs[i].Port, err)
		}
		outputs[i].Blob = ref.ID
		ids = append(ids, ref.ID)
	}
	return ids, nil
}

// outputItems returns inline items or reads offloaded ones.
func (s *Store) outputItems(ctx context.Context, tenantID uuid.UUID, items []byte, blobID pgtype.Text) (json.RawMessage, error) {
	if items != nil || !blobID.Valid {
		return items, nil
	}
	if s.blobs == nil {
		return nil, fmt.Errorf("store: output %s is offloaded but no blob store is configured", blobID.String)
	}
	r, err := s.blobs.Open(ctx, tenantID, blobID.String)
	if err != nil {
		return nil, fmt.Errorf("store: read offloaded output %s: %w", blobID.String, err)
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("store: read offloaded output %s: %w", blobID.String, err)
	}
	return b, nil
}
