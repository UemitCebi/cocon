package schema_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"cocon.xebi.io/internal/schema"
)

func infer(t *testing.T, items string) string {
	t.Helper()
	s, err := schema.InferItems([]byte(items))
	if err != nil {
		t.Fatal(err)
	}
	b, err := schema.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInferItems(t *testing.T) {
	tests := []struct{ name, items, want string }{
		{"empty port", `[]`, ``},
		{"scalars", `[{"json":{"id":1,"price":9.5,"name":"a","ok":true,"none":null}}]`,
			`{"type":"object","properties":{"id":{"type":"integer"},"name":{"type":"string"},"none":{"type":"null"},"ok":{"type":"boolean"},"price":{"type":"number"}},"required":["id","name","none","ok","price"]}`},
		{"optional field and integer widened to number", `[{"json":{"id":1,"v":2}},{"json":{"id":2,"v":2.5,"note":"x"}}]`,
			`{"type":"object","properties":{"id":{"type":"integer"},"note":{"type":"string"},"v":{"type":"number"}},"required":["id","v"]}`},
		{"nullable union", `[{"json":{"a":"x"}},{"json":{"a":null}}]`,
			`{"type":"object","properties":{"a":{"type":["null","string"]}},"required":["a"]}`},
		{"large integers stay integers", `[{"json":{"id":9007199254740993123}}]`,
			`{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"]}`},
		{"nested objects and arrays", `[{"json":{"lines":[{"sku":"A","qty":1},{"sku":"B"}],"tags":[]}}]`,
			`{"type":"object","properties":{"lines":{"type":"array","items":{"type":"object","properties":{"qty":{"type":"integer"},"sku":{"type":"string"}},"required":["sku"]}},"tags":{"type":"array"}},"required":["lines","tags"]}`},
		{"date-time only if every string matches", `[{"json":{"at":"2026-12-12T10:00:00Z","b":"2026-12-12T10:00:00+01:00"}},{"json":{"at":"2026-12-13T08:30:00.5Z","b":"tomorrow"}}]`,
			`{"type":"object","properties":{"at":{"type":"string","format":"date-time"},"b":{"type":"string"}},"required":["at","b"]}`},
		{"format survives null", `[{"json":{"at":"2026-12-12T10:00:00Z"}},{"json":{"at":null}}]`,
			`{"type":"object","properties":{"at":{"type":["null","string"],"format":"date-time"}},"required":["at"]}`},
		{"object or scalar", `[{"json":{"x":{"a":1}}},{"json":{"x":"s"}}]`,
			`{"type":"object","properties":{"x":{"type":["object","string"],"properties":{"a":{"type":"integer"}},"required":["a"]}},"required":["x"]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := infer(t, tt.items); got != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

func TestLimits(t *testing.T) {
	// Only MaxItems items are sampled: a field appearing later is unknown.
	var b strings.Builder
	b.WriteString("[")
	for i := 0; i <= schema.MaxItems; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		if i == schema.MaxItems {
			b.WriteString(`{"json":{"late":1}}`)
		} else {
			b.WriteString(`{"json":{"a":1}}`)
		}
	}
	b.WriteString("]")
	if got := infer(t, b.String()); strings.Contains(got, "late") {
		t.Errorf("item beyond the sample was read: %s", got)
	}

	wide := map[string]any{}
	for i := 0; i < schema.MaxProperties+5; i++ {
		wide[fmt.Sprintf("f%03d", i)] = i
	}
	s := schema.Infer(wide)
	if len(s.Properties) != schema.MaxProperties || !s.Truncated {
		t.Errorf("wide object: %d properties, truncated %v", len(s.Properties), s.Truncated)
	}

	var deep any = "leaf"
	for i := 0; i < schema.MaxDepth+3; i++ {
		deep = map[string]any{"d": deep}
	}
	out, _ := json.Marshal(schema.Infer(deep))
	if !strings.Contains(string(out), `"x-cocon-truncated":true`) {
		t.Errorf("deep value not truncated: %s", out)
	}
}

func TestGoValuesAndMergeIsPure(t *testing.T) {
	type point struct {
		X int `json:"x"`
	}
	s := schema.Infer(map[string]any{"n": 3, "f": 1.5, "p": point{1}, "ints": []int{1, 2}})
	b, _ := json.Marshal(s)
	want := `{"type":"object","properties":{"f":{"type":"number"},"ints":{"type":"array","items":{"type":"integer"}},"n":{"type":"integer"},"p":{"type":"object","properties":{"x":{"type":"integer"}},"required":["x"]}},"required":["f","ints","n","p"]}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}

	a := schema.Infer(map[string]any{"x": 1})
	before, _ := json.Marshal(a)
	schema.Merge(a, schema.Infer(map[string]any{"y": "s"}))
	after, _ := json.Marshal(a)
	if string(before) != string(after) {
		t.Errorf("Merge modified its input: %s → %s", before, after)
	}
}

func TestTypesRoundTrip(t *testing.T) {
	var s schema.Schema
	if err := json.Unmarshal([]byte(`{"type":["null","string"],"properties":{"a":{"type":"integer"}}}`), &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Type) != 2 || s.Properties["a"].Type[0] != "integer" {
		t.Errorf("decoded %+v", s)
	}
}
