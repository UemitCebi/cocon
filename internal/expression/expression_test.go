package expression

import (
	"encoding/json"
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

func TestTimezone(t *testing.T) {
	v, err := Compile(`{{ date("2026-01-01 12:00:00", "2006-01-02 15:04:05").Format("Z07:00") }}`, Options{Timezone: "Europe/Berlin"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := v.Eval(Env{})
	if err != nil || got != "+01:00" {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestDates(t *testing.T) {
	cases := map[string]string{
		`{{ date("2026-01-01 12:00:00").Format("15:04 Z07:00") }}`:                   "12:00 +01:00",
		`{{ date("2026-07-01T12:00:00Z").Format("15:04 Z07:00") }}`:                  "12:00 Z",
		`{{ date(date("2026-07-01T12:00:00Z")).Format("15:04") }}`:                   "14:00",
		`{{ date("01.02.2026", "02.01.2006").Month().String() }}`:                    "February",
		`{{ date("2026-01-01 12:00", "2006-01-02 15:04", "UTC").Format("Z07:00") }}`: "Z",
		`{{ now().Location().String() == "Europe/Berlin" }}`:                         "true",
		`{{ now().Sub(date("2020-01-01")).Hours() > 0 }}`:                            "true",
	}
	for code, want := range cases {
		v, err := Compile(code+" ", Options{Timezone: "Europe/Berlin"}) // trailing space: still a single expression
		if err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		got, err := v.Eval(Env{})
		if err != nil || Stringify(got) != want {
			t.Errorf("%s = %v (%v), want %s", code, got, err, want)
		}
	}
	v, _ := Compile(`{{ date("not a date") }}`, Options{})
	if _, err := v.Eval(Env{}); err == nil {
		t.Error("invalid date parsed")
	}
}

func TestNormalizeDoesNotMutate(t *testing.T) {
	in := map[string]any{"n": json.Number("1")}
	_ = Normalize(in)
	if _, ok := in["n"].(json.Number); !ok {
		t.Fatal("input mutated")
	}
}
