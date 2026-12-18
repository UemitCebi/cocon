package expression

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func eval(t *testing.T, param any, env Env) any {
	t.Helper()
	v, err := Compile(param, Options{})
	if err != nil {
		t.Fatalf("compile %v: %v", param, err)
	}
	got, err := v.Eval(env)
	if err != nil {
		t.Fatalf("eval %v: %v", param, err)
	}
	return got
}

func TestEval(t *testing.T) {
	env := Env{
		JSON:      Normalize(map[string]any{"name": "Ada", "age": json.Number("36"), "id": json.Number("9007199254740993"), "price": json.Number("1.5"), "tags": []any{"a", "b"}}).(map[string]any),
		Index:     2,
		Vars:      map[string]any{"base": "https://api.example.com"},
		Execution: map[string]any{"id": "e1", "mode": "manual"},
	}
	cases := []struct {
		name  string
		param any
		want  any
	}{
		{"literal string", "hello", "hello"},
		{"literal number stays", json.Number("7"), json.Number("7")},
		{"single expression keeps type", "{{ json.age }}", 36},
		{"whitespace around single expression", "  {{ json.age > 18 }} ", true},
		{"template renders text", "Hi {{ json.name }}, {{ json.age }}!", "Hi Ada, 36!"},
		{"large integer exact", "{{ json.id }}", 9007199254740993},
		{"large integer in template", "id={{ json.id }}", "id=9007199254740993"},
		{"float", "{{ json.price * 2 }}", 3.0},
		{"array in template is JSON", "{{ json.tags }}|", `["a","b"]|`},
		{"missing field is nil", "{{ json.missing }}", nil},
		{"missing field renders empty", "x{{ json.missing }}y", "xy"},
		{"item index", "{{ item.index }}", 2},
		{"vars", "{{ vars.base + '/users' }}", "https://api.example.com/users"},
		{"execution", "{{ execution.mode }}", "manual"},
		{"builtin", "{{ upper(json.name) }}", "ADA"},
		{"map literal with braces", "{{ {a: {b: json.age}}.a.b }}", 36},
		{"closing braces in string", `{{ "}}" + json.name }}`, "}}Ada"},
		{"nested params", map[string]any{"x": "{{ json.age }}", "y": []any{"{{ json.name }}", 1}}, map[string]any{"x": 36, "y": []any{"Ada", 1}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := eval(t, c.param, env); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %#v, want %#v", got, c.want)
			}
		})
	}
}

func TestCompileErrors(t *testing.T) {
	cases := map[string]struct {
		param any
		want  string
	}{
		"unknown variable":   {"{{ jsn.x }}", "unknown name jsn"},
		"syntax":             {"{{ json. }}", "in {{ json. }}"},
		"missing close":      {"{{ json.x ", `missing "}}"`},
		"empty":              {"{{ }}", "empty expression"},
		"path in nested map": {map[string]any{"rules": []any{map[string]any{"condition": "{{ ) }}"}}}, "rules[0].condition"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := Check(c.param)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want error containing %q", err, c.want)
			}
		})
	}
}

func TestEvalErrorNamesPath(t *testing.T) {
	v, err := Compile(map[string]any{"n": "{{ json.a / json.b }}"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = v.Eval(Env{JSON: map[string]any{"a": 1, "b": "x"}})
	if err == nil || !strings.HasPrefix(err.Error(), "n: ") {
		t.Fatalf("got %v", err)
	}
}

func TestNoHostAccess(t *testing.T) {
	// expr has no IO builtins; make sure nothing obvious slipped in.
	for _, code := range []string{`{{ env("HOME") }}`, `{{ exec("ls") }}`, `{{ readFile("/etc/passwd") }}`} {
		if err := Check(code); err == nil {
			t.Errorf("%s compiled", code)
		}
	}
}

func TestLimits(t *testing.T) {
	big := "{{ " + strings.Repeat("1 + ", 3000) + "1 }}"
	if err := Check(big); err == nil {
		t.Error("oversized expression compiled")
	}
	// Memory budget: building a huge array fails instead of exhausting memory.
	v, err := Compile("{{ map(1..100000000, #) }}", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Eval(Env{}); err == nil {
		t.Error("huge allocation succeeded")
	}
}

// exact decodes JSON keeping numbers as written (json.Number).
func exact(t *testing.T, b []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestConformance runs the expression conformance corpus (ADR 0022): an
// expr upgrade or a change here that alters a result fails this test.
func TestConformance(t *testing.T) {
	raw, err := os.ReadFile("testdata/conformance.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Cases []struct {
			Param string          `json:"param"`
			JSON  json.RawMessage `json:"json"`
			Vars  json.RawMessage `json:"vars"`
			Nodes json.RawMessage `json:"nodes"`
			TZ    string          `json:"tz"`
			Want  json.RawMessage `json:"want"`
			Error string          `json:"error"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	decode := func(b json.RawMessage) map[string]any {
		if len(b) == 0 {
			return nil
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		n, _ := Normalize(m).(map[string]any)
		return n
	}
	for _, c := range corpus.Cases {
		tz := c.TZ
		if tz == "" {
			tz = "Europe/Berlin"
		}
		v, err := Compile(c.Param, Options{Timezone: tz})
		var got any
		if err == nil {
			got, err = v.Eval(Env{JSON: decode(c.JSON), Vars: decode(c.Vars), Nodes: decode(c.Nodes)})
		}
		if c.Error != "" {
			if err == nil || !strings.Contains(err.Error(), c.Error) {
				t.Errorf("%s: got %v, %v; want error containing %q", c.Param, got, err, c.Error)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.Param, err)
			continue
		}
		gotJSON, err := json.Marshal(got)
		if err != nil {
			t.Errorf("%s: marshal %v: %v", c.Param, got, err)
			continue
		}
		if !reflect.DeepEqual(exact(t, gotJSON), exact(t, c.Want)) {
			t.Errorf("%s = %s, want %s", c.Param, gotJSON, c.Want)
		}
	}
}

func TestNormalizeDoesNotMutate(t *testing.T) {
	in := map[string]any{"n": json.Number("1")}
	_ = Normalize(in)
	if _, ok := in["n"].(json.Number); !ok {
		t.Fatal("input mutated")
	}
}

func TestFirstErrorIsDeterministic(t *testing.T) {
	v, err := Compile(map[string]any{"b": "{{ 1/0 }}", "a": "{{ json.x.y }}", "c": "{{ 1/0 }}"}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if _, err := v.Eval(Env{}); err == nil || !strings.HasPrefix(err.Error(), "a:") {
			t.Fatalf("want the error of key a first, got %v", err)
		}
	}
}

func TestExtraNames(t *testing.T) {
	if _, err := Compile("{{ params.x }}", Options{}); err == nil {
		t.Fatal("params must be unknown to workflow expressions")
	}
	v, err := Compile(map[string]any{"a": "{{ params.x + 1 }}", "b": "id-{{ json.id }}", "c": "{{ response.body.ok }}"},
		Options{Extra: []string{"params", "response", "json"}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := v.Eval(Env{JSON: map[string]any{"id": 7},
		Extra: map[string]any{"params": map[string]any{"x": 1}, "response": map[string]any{"body": map[string]any{"ok": true}}, "json": "ignored"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, map[string]any{"a": 2, "b": "id-7", "c": true}) {
		t.Errorf("got %#v", got)
	}
}
