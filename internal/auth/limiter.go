package auth

import (
	"sync"
	"time"
)

// Limiter counts failures per key in a fixed window: after Max failures a key
// is blocked until its window ends. It is process-local (ADR 0019).
type Limiter struct {
	Max    int
	Window time.Duration
	now    func() time.Time
	mu     sync.Mutex
	keys   map[string]*window
}

type window struct {
	start    time.Time
	failures int
}

// NewLimiter returns a limiter allowing max failures per window.
func NewLimiter(maxFailures int, w time.Duration) *Limiter {
	return &Limiter{Max: maxFailures, Window: w, now: time.Now, keys: map[string]*window{}}
}

// Allowed reports whether key may attempt again.
func (l *Limiter) Allowed(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.current(key)
	return w == nil || w.failures < l.Max
}

// Fail records a failed attempt.
func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.current(key)
	if w == nil {
		w = &window{start: l.now()}
		l.keys[key] = w
	}
	w.failures++
	if len(l.keys) > 10000 {
		l.prune()
	}
}

// Reset forgets a key after a successful attempt.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.keys, key)
}

func (l *Limiter) current(key string) *window {
	w, ok := l.keys[key]
	if !ok {
		return nil
	}
	if l.now().Sub(w.start) >= l.Window {
		delete(l.keys, key)
		return nil
	}
	return w
}

func (l *Limiter) prune() {
	for k, w := range l.keys {
		if l.now().Sub(w.start) >= l.Window {
			delete(l.keys, k)
		}
	}
}
