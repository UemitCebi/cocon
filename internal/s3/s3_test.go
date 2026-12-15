package s3_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"cocon.xebi.io/internal/s3"
	"cocon.xebi.io/internal/s3/s3test"
)

// TestRoundTrip: every operation against a real S3 implementation, with keys
// that need encoding, paging, missing objects and a wrong secret.
func TestRoundTrip(t *testing.T) {
	cfg := s3test.Start(t, "reports")
	c, err := s3.New(cfg, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	key := "2026/Dezember übersicht+1 (final).csv"
	body := "id,total\n1,10\n"
	put, err := c.Put(ctx, "reports", key, strings.NewReader(body), int64(len(body)), "text/csv")
	if err != nil {
		t.Fatal(err)
	}
	if put.ETag == "" {
		t.Error("no etag")
	}
	head, err := c.Head(ctx, "reports", key)
	if err != nil || head.Size != int64(len(body)) || head.ContentType != "text/csv" || head.LastModified.IsZero() {
		t.Fatalf("head %+v %v", head, err)
	}
	rc, obj, err := c.Get(ctx, "reports", key)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != body || obj.ETag != put.ETag {
		t.Errorf("get %q %+v", got, obj)
	}
	// An empty object.
	if _, err := c.Put(ctx, "reports", "empty", strings.NewReader(""), 0, ""); err != nil {
		t.Fatal(err)
	}

	// Paging: 5 more objects under a prefix, 2 per page.
	for i := range 5 {
		if _, err := c.Put(ctx, "reports", fmt.Sprintf("daily/%d.csv", i), strings.NewReader("x"), 1, ""); err != nil {
			t.Fatal(err)
		}
	}
	var keys []string
	token := ""
	for pages := 0; ; pages++ {
		objs, next, err := c.List(ctx, "reports", "daily/", token, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range objs {
			keys = append(keys, o.Key)
		}
		if next == "" {
			if pages != 2 {
				t.Errorf("%d pages", pages+1)
			}
			break
		}
		token = next
	}
	if strings.Join(keys, ",") != "daily/0.csv,daily/1.csv,daily/2.csv,daily/3.csv,daily/4.csv" {
		t.Errorf("keys %v", keys)
	}

	if err := c.Delete(ctx, "reports", key); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Head(ctx, "reports", key); !s3.IsNotFound(err) {
		t.Errorf("after delete: %v", err)
	}
	if _, _, err := c.Get(ctx, "reports", "missing"); !s3.IsNotFound(err) {
		t.Errorf("missing: %v", err)
	}
	if err := c.Delete(ctx, "reports", "missing"); err != nil {
		t.Errorf("deleting a missing object: %v", err)
	}
	if _, _, err := c.Get(ctx, "no-such-bucket", "x"); !s3.IsNotFound(err) {
		t.Errorf("missing bucket: %v", err)
	}

	bad := cfg
	bad.SecretAccessKey = "wrong"
	bc, _ := s3.New(bad, http.DefaultClient)
	var se *s3.Error
	if _, _, err = bc.Get(ctx, "reports", "empty"); !errors.As(err, &se) || se.Status != 403 || se.Retryable() || strings.Contains(err.Error(), "wrong") {
		t.Errorf("wrong secret: %v", err)
	}
}
