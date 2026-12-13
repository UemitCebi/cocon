package api

import (
	"testing"
	"time"
)

func TestRateLimiter(t *testing.T) {
	now := time.Unix(0, 0)
	l := newRateLimiter(func() time.Time { return now })
	for i := range 3 {
		if _, ok := l.allow("k", 3); !ok {
			t.Fatalf("request %d must pass (burst = limit)", i)
		}
	}
	wait, ok := l.allow("k", 3)
	if ok || wait != 20*time.Second {
		t.Fatalf("4th request: ok=%v wait=%s, want refused with 20s", ok, wait)
	}
	if _, ok := l.allow("other", 3); !ok {
		t.Error("keys are independent")
	}
	now = now.Add(20 * time.Second)
	if _, ok := l.allow("k", 3); !ok {
		t.Error("one token after 20s")
	}
	if _, ok := l.allow("k", 3); ok {
		t.Error("only one token after 20s")
	}
	now = now.Add(time.Hour)
	l.evict(now)
	if len(l.buckets) != 0 {
		t.Errorf("idle buckets must be evicted: %d", len(l.buckets))
	}
}
