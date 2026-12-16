package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/s3"
)

// S3 keeps blobs in a bucket under {prefix}{tenant}/{aa}/{hex} (ADR 0038).
// Data is staged to a local temporary file while hashing, so the key is
// known before the upload and the size is fixed.
type S3 struct {
	client  *s3.Client
	bucket  string
	prefix  string
	tmpDir  string
	maxSize int64
}

var _ Backend = (*S3)(nil)

// NewS3 stores blobs in bucket below prefix ("" or ending in "/" — a
// missing slash is added); temporary files go to tmpDir ("" is the
// system's temporary directory).
func NewS3(client *s3.Client, bucket, prefix, tmpDir string, maxSize int64) (*S3, error) {
	if bucket == "" {
		return nil, errors.New("blob: S3 bucket is required")
	}
	prefix = strings.Trim(prefix, "/")
	if prefix != "" {
		prefix += "/"
	}
	if tmpDir == "" {
		tmpDir = os.TempDir()
	}
	return &S3{client: client, bucket: bucket, prefix: prefix, tmpDir: tmpDir, maxSize: maxSize}, nil
}

// Check lists one key below the prefix, so wrong credentials, endpoints or
// bucket names fail at startup.
func (b *S3) Check(ctx context.Context) error {
	if _, _, err := b.client.List(ctx, b.bucket, b.prefix, "", 1); err != nil {
		return fmt.Errorf("blob: S3 bucket %q: %w", b.bucket, err)
	}
	return nil
}

// Stage writes r to a temporary file while hashing it.
func (b *S3) Stage(r io.Reader) (*Staged, error) {
	s, err := stage(b.tmpDir, b.maxSize, r)
	if err != nil {
		return nil, err
	}
	s.commit = b.commit
	return s, nil
}

// commit uploads the staged file unless the object exists already (same
// key, same content). The store calls it with the blob's row locked, so
// garbage collection cannot delete the object between Head and use.
func (b *S3) commit(ctx context.Context, tenant uuid.UUID, s *Staged) error {
	key := b.key(tenant, s.ID)
	if _, err := b.client.Head(ctx, b.bucket, key); err == nil {
		return nil
	} else if !s3.IsNotFound(err) {
		return fmt.Errorf("blob: %w", err)
	}
	f, err := os.Open(s.tmp)
	if err != nil {
		return fmt.Errorf("blob: %w", err)
	}
	defer func() { _ = f.Close() }()
	if _, err := b.client.Put(ctx, b.bucket, key, f, s.Size, "application/octet-stream"); err != nil {
		return fmt.Errorf("blob: %w", err)
	}
	return nil
}

// Open opens a tenant's blob; the body streams from S3.
func (b *S3) Open(ctx context.Context, tenant uuid.UUID, id string) (io.ReadCloser, error) {
	if !ValidID(id) {
		return nil, ErrNotFound
	}
	body, _, err := b.client.Get(ctx, b.bucket, b.key(tenant, id))
	if s3.IsNotFound(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("blob: %w", err)
	}
	return body, nil
}

// Remove deletes a tenant's blob; a missing object is not an error.
func (b *S3) Remove(ctx context.Context, tenant uuid.UUID, id string) error {
	if !ValidID(id) {
		return ErrNotFound
	}
	if err := b.client.Delete(ctx, b.bucket, b.key(tenant, id)); err != nil && !s3.IsNotFound(err) {
		return fmt.Errorf("blob: %w", err)
	}
	return nil
}

func (b *S3) key(tenant uuid.UUID, id string) string { return b.prefix + relPath(tenant, id) }
