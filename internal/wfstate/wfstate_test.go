package wfstate

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b any
		want int
	}{
		{json.Number("10"), json.Number("9"), 1},
		{json.Number("9007199254740993"), json.Number("9007199254740992"), 1},
		{json.Number("1.50"), 1.5, 0},
		{"2026-01-03T10:00:00+02:00", "2026-01-03T07:59:59Z", 1}, // as times, not text
		{"2026-01-01T00:00:00Z", "2026-01-01T00:00:00.000Z", 0},
		{"b", "a", 1},
		{"2026-01-01", "2025-12-31", 1}, // dates compare as text
	}
	for _, c := range cases {
		got, err := Compare(c.a, c.b)
		if err != nil || got != c.want {
			t.Errorf("Compare(%v, %v) = %d, %v; want %d", c.a, c.b, got, err, c.want)
		}
	}
	for _, bad := range [][2]any{{json.Number("1"), "1"}, {true, false}, {"a", map[string]any{}}} {
		if _, err := Compare(bad[0], bad[1]); !errors.Is(err, ErrMixedKinds) {
			t.Errorf("Compare(%v, %v): %v", bad[0], bad[1], err)
		}
	}
}

func TestCheckAndApply(t *testing.T) {
	s := map[string]any{"a": 1, "b": "x"}
	Apply(s, map[string]any{"a": nil, "c": true})
	if _, ok := s["a"]; ok || s["c"] != true || s["b"] != "x" {
		t.Errorf("apply: %v", s)
	}
	if b, err := Check(nil); err != nil || string(b) != "{}" {
		t.Errorf("empty: %s %v", b, err)
	}
	for _, k := range []string{"", "1a", "a-b", "a.b", strings.Repeat("k", 65)} {
		if _, err := Check(map[string]any{k: 1}); err == nil {
			t.Errorf("key %q accepted", k)
		}
	}
	many := map[string]any{}
	for i := range MaxKeys + 1 {
		many["k"+strings.Repeat("x", i%3)+string(rune('a'+i%26))+string(rune('a'+i/26))] = i
	}
	if _, err := Check(many); err == nil {
		t.Error("too many keys accepted")
	}
	if _, err := Check(map[string]any{"big": strings.Repeat("x", MaxBytes)}); err == nil {
		t.Error("too large state accepted")
	}
}
