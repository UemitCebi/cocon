package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/pkg/sdk"
)

// PutBlob implements sdk.Blobs: binary data is stored for the run's tenant
// (ADR 0024).
func (in *input) PutBlob(ctx context.Context, r io.Reader, meta sdk.BlobMeta) (sdk.BlobRef, error) {
	return in.store.PutBlob(ctx, in.tenantID, r, meta)
}

// OpenBlob implements sdk.Blobs; other tenants' blobs are not found.
func (in *input) OpenBlob(ctx context.Context, ref sdk.BlobRef) (io.ReadCloser, error) {
	r, _, err := in.store.OpenBlob(ctx, in.tenantID, ref.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, sdk.Permanent(fmt.Errorf("binary data %s not found", ref.ID))
	}
	return r, err
}

// blobIDs returns the blobs that items reference.
func blobIDs(items []sdk.Item) []string {
	var ids []string
	for _, it := range items {
		for _, k := range slices.Sorted(maps.Keys(it.Binary)) {
			ids = append(ids, it.Binary[k].ID)
		}
	}
	return ids
}

// checkBlobs makes sure that items reference only the tenant's blobs: a
// node cannot smuggle another tenant's content hash into its output.
func (e *Engine) checkBlobs(ctx context.Context, p *store.StartParams, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	if err := e.store.CheckBlobs(ctx, p.TenantID, ids); err != nil {
		return err
	}
	p.BlobIDs = ids
	return nil
}

// encodeItems is the persisted form of trigger items given as sdk.Items
// (lineage dropped: it refers to another execution).
func encodeItems(items []sdk.Item) (json.RawMessage, error) {
	out := make([]sdk.Item, len(items))
	for i, it := range items {
		if it.JSON == nil {
			it.JSON = map[string]any{}
		}
		it.Lineage = nil
		out[i] = it
	}
	return json.Marshal(out)
}
