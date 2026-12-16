package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

// FS keeps blobs under {root}/{tenant}/{aa}/{hex}; temporary files are
// written to {root}/tmp first, on the same filesystem, and renamed.
type FS struct {
	root    string
	maxSize int64
}

var _ Backend = (*FS)(nil)

// NewFS creates the directory layout under root.
func NewFS(root string, maxSize int64) (*FS, error) {
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o750); err != nil {
		return nil, fmt.Errorf("blob: %w", err)
	}
	return &FS{root: root, maxSize: maxSize}, nil
}

// Stage writes r to {root}/tmp while hashing it.
func (f *FS) Stage(r io.Reader) (*Staged, error) {
	s, err := stage(filepath.Join(f.root, "tmp"), f.maxSize, r)
	if err != nil {
		return nil, err
	}
	s.commit = f.commit
	return s, nil
}

func (f *FS) commit(_ context.Context, tenant uuid.UUID, s *Staged) error {
	dst := f.path(tenant, s.ID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return fmt.Errorf("blob: %w", err)
	}
	if err := os.Rename(s.tmp, dst); err != nil {
		return fmt.Errorf("blob: %w", err)
	}
	return nil
}

// Open opens a tenant's blob.
func (f *FS) Open(_ context.Context, tenant uuid.UUID, id string) (io.ReadCloser, error) {
	if !ValidID(id) {
		return nil, ErrNotFound
	}
	file, err := os.Open(f.path(tenant, id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return file, err
}

// Remove deletes a tenant's blob; a missing file is not an error.
func (f *FS) Remove(_ context.Context, tenant uuid.UUID, id string) error {
	if !ValidID(id) {
		return ErrNotFound
	}
	err := os.Remove(f.path(tenant, id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (f *FS) path(tenant uuid.UUID, id string) string {
	return filepath.Join(f.root, filepath.FromSlash(relPath(tenant, id)))
}
