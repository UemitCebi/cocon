package sdk

import (
	"context"
	"io"
)

// BlobRef references binary data in the engine's blob store. Items carry
// references only, never the bytes.
type BlobRef struct {
	ID       string `json:"id"` // "sha256:<hex>", content-addressed
	Size     int64  `json:"size"`
	MimeType string `json:"mimeType,omitempty"`
	FileName string `json:"fileName,omitempty"`
}

// BlobMeta describes binary data being stored.
type BlobMeta struct {
	MimeType string
	FileName string
}

// Blobs is implemented by engines that store binary data (optional, like
// Suspender). Use PutBlob and OpenBlob instead of asserting it.
type Blobs interface {
	// PutBlob stores the bytes read from r and returns their reference.
	PutBlob(ctx context.Context, r io.Reader, meta BlobMeta) (BlobRef, error)
	// OpenBlob opens referenced bytes. References of other tenants or
	// unknown blobs are not found.
	OpenBlob(ctx context.Context, ref BlobRef) (io.ReadCloser, error)
}

// PutBlob stores binary data through the engine; ErrUnsupported if the
// engine has no blob store.
func PutBlob(ctx context.Context, in Input, r io.Reader, meta BlobMeta) (BlobRef, error) {
	if b, ok := in.(Blobs); ok {
		return b.PutBlob(ctx, r, meta)
	}
	return BlobRef{}, ErrUnsupported
}

// OpenBlob opens binary data through the engine; ErrUnsupported if the
// engine has no blob store.
func OpenBlob(ctx context.Context, in Input, ref BlobRef) (io.ReadCloser, error) {
	if b, ok := in.(Blobs); ok {
		return b.OpenBlob(ctx, ref)
	}
	return nil, ErrUnsupported
}
