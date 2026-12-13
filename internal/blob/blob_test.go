package blob_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/blob"
)

func TestFS(t *testing.T) {
	fs, err := blob.NewFS(t.TempDir(), 10)
	if err != nil {
		t.Fatal(err)
	}
	a, b := uuid.New(), uuid.New()
	s, err := fs.Stage(strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" || s.Size != 5 || !blob.ValidID(s.ID) {
		t.Fatalf("staged %+v", s)
	}
	if err := s.Commit(a); err != nil {
		t.Fatal(err)
	}
	r, err := fs.Open(a, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	_ = r.Close()
	if string(got) != "hello" {
		t.Errorf("read %q", got)
	}
	if _, err := fs.Open(b, s.ID); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("other tenant: %v", err)
	}
	if _, err := fs.Open(a, "sha256:../../etc"); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("bad id: %v", err)
	}
	if _, err := fs.Stage(strings.NewReader("more than ten bytes")); !errors.Is(err, blob.ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
	if err := fs.Remove(a, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Open(a, s.ID); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("after remove: %v", err)
	}
	if err := fs.Remove(a, s.ID); err != nil {
		t.Errorf("second remove: %v", err)
	}
}
