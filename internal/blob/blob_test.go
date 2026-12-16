package blob_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/blob"
	"cocon.xebi.io/internal/s3"
	"cocon.xebi.io/internal/s3/s3test"
)

func TestFS(t *testing.T) {
	fs, err := blob.NewFS(t.TempDir(), 10)
	if err != nil {
		t.Fatal(err)
	}
	testBackend(t, fs)
}

func TestS3(t *testing.T) {
	cfg := s3test.Start(t, "blobs")
	c, err := s3.New(cfg, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := blob.NewS3(c, "", "", "", 10); err == nil {
		t.Error("no bucket accepted")
	}
	missing, _ := blob.NewS3(c, "no-such-bucket", "", "", 10)
	if err := missing.Check(context.Background()); err == nil {
		t.Error("missing bucket passed the check")
	}
	b, err := blob.NewS3(c, "blobs", "/cocon/", t.TempDir(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	testBackend(t, b)

	// Objects live under the prefix; committing identical content twice is fine.
	tenant := uuid.New()
	s, err := b.Stage(strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.Commit(context.Background(), tenant); err != nil {
			t.Fatal(err)
		}
	}
	s.Discard()
	key := "cocon/" + tenant.String() + "/2c/" + s.ID[len("sha256:"):]
	if o, err := c.Head(context.Background(), "blobs", key); err != nil || o.Size != 5 {
		t.Errorf("object %s: %+v %v", key, o, err)
	}
}

func testBackend(t *testing.T, be blob.Backend) {
	t.Helper()
	ctx := context.Background()
	a, b := uuid.New(), uuid.New()
	s, err := be.Stage(strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" || s.Size != 5 || !blob.ValidID(s.ID) {
		t.Fatalf("staged %+v", s)
	}
	if err := s.Commit(ctx, a); err != nil {
		t.Fatal(err)
	}
	s.Discard()
	r, err := be.Open(ctx, a, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	_ = r.Close()
	if string(got) != "hello" {
		t.Errorf("read %q", got)
	}
	if _, err := be.Open(ctx, b, s.ID); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("other tenant: %v", err)
	}
	if _, err := be.Open(ctx, a, "sha256:../../etc"); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("bad id: %v", err)
	}
	if _, err := be.Stage(strings.NewReader("more than ten bytes")); !errors.Is(err, blob.ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
	if err := be.Remove(ctx, a, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := be.Open(ctx, a, s.ID); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("after remove: %v", err)
	}
	if err := be.Remove(ctx, a, s.ID); err != nil {
		t.Errorf("second remove: %v", err)
	}
}
