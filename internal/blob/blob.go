// Package blob stores binary data on the filesystem, content-addressed per
// tenant (ADR 0024). It knows nothing about the database: the store keeps
// the blobs table in step and serializes writers with garbage collection.
package blob

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

// FS keeps blobs under {root}/{tenant}/{aa}/{hex}; temporary files are
// written to {root}/tmp first, on the same filesystem, and renamed.
type FS struct {
	root    string
	maxSize int64
}

// NewFS creates the directory layout under root.
func NewFS(root string, maxSize int64) (*FS, error) {
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o750); err != nil {
		return nil, fmt.Errorf("blob: %w", err)
	}
	return &FS{root: root, maxSize: maxSize}, nil
}

// Staged is data written to a temporary file with its ID; Commit moves it
// into place, Discard removes it.
type Staged struct {
	ID   string
	Size int64
	tmp  string
	fs   *FS
}

// Stage writes r to a temporary file while hashing it.
func (f *FS) Stage(r io.Reader) (*Staged, error) {
	tmp, err := os.CreateTemp(filepath.Join(f.root, "tmp"), "blob-*")
	if err != nil {
		return nil, fmt.Errorf("blob: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, f.maxSize+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > f.maxSize {
		err = fmt.Errorf("%w: more than %d bytes", ErrTooLarge, f.maxSize)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	return &Staged{ID: "sha256:" + hex.EncodeToString(h.Sum(nil)), Size: n, tmp: tmp.Name(), fs: f}, nil
}

// Commit moves the staged data to its final place (replacing identical
// content if it exists).
func (s *Staged) Commit(tenant uuid.UUID) error {
	dst := s.fs.path(tenant, s.ID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return fmt.Errorf("blob: %w", err)
	}
	if err := os.Rename(s.tmp, dst); err != nil {
		return fmt.Errorf("blob: %w", err)
	}
	return nil
}

// Discard removes the temporary file (after Commit it does nothing).
func (s *Staged) Discard() { _ = os.Remove(s.tmp) }

// Open opens a tenant's blob.
func (f *FS) Open(tenant uuid.UUID, id string) (io.ReadCloser, error) {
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
func (f *FS) Remove(tenant uuid.UUID, id string) error {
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
	hexID := id[len("sha256:"):]
	return filepath.Join(f.root, tenant.String(), hexID[:2], hexID)
}
