// Package blob stores binary data content-addressed per tenant (ADR 0024)
// in a backend: a filesystem directory (FS) or an S3 bucket (S3, ADR 0038).
// It knows nothing about the database: the store keeps the blobs table in
// step and serializes writers with garbage collection.
package blob

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"

	"github.com/google/uuid"
)

// ErrTooLarge reports data above the configured maximum.
var ErrTooLarge = errors.New("blob: data too large")

// ErrNotFound reports a missing blob.
var ErrNotFound = errors.New("blob: not found")

var idPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ValidID reports whether id has the form "sha256:<64 hex>".
func ValidID(id string) bool { return idPattern.MatchString(id) }

// Backend holds the bytes of blobs.
type Backend interface {
	// Stage writes r to a temporary file while hashing it; ErrTooLarge
	// above the maximum size.
	Stage(r io.Reader) (*Staged, error)
	// Open opens a tenant's blob; ErrNotFound if it is missing or id is
	// not a valid ID.
	Open(ctx context.Context, tenant uuid.UUID, id string) (io.ReadCloser, error)
	// Remove deletes a tenant's blob; a missing blob is not an error.
	Remove(ctx context.Context, tenant uuid.UUID, id string) error
}

// Staged is data written to a temporary file with its ID; Commit moves it
// into the backend, Discard removes the temporary file.
type Staged struct {
	ID     string
	Size   int64
	tmp    string
	commit func(ctx context.Context, tenant uuid.UUID, s *Staged) error
}

// Commit stores the staged data as the tenant's blob (replacing identical
// content if it exists).
func (s *Staged) Commit(ctx context.Context, tenant uuid.UUID) error {
	return s.commit(ctx, tenant, s)
}

// Discard removes the temporary file (after an FS commit it does nothing).
func (s *Staged) Discard() { _ = os.Remove(s.tmp) }

// stage writes r to a temporary file in dir while hashing it.
func stage(dir string, maxSize int64, r io.Reader) (*Staged, error) {
	tmp, err := os.CreateTemp(dir, "blob-*")
	if err != nil {
		return nil, fmt.Errorf("blob: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, maxSize+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxSize {
		err = fmt.Errorf("%w: more than %d bytes", ErrTooLarge, maxSize)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	return &Staged{ID: "sha256:" + hex.EncodeToString(h.Sum(nil)), Size: n, tmp: tmp.Name()}, nil
}

// relPath is a blob's place below the backend's root: {tenant}/{aa}/{hex}.
func relPath(tenant uuid.UUID, id string) string {
	hexID := id[len("sha256:"):]
	return tenant.String() + "/" + hexID[:2] + "/" + hexID
}
