package schema_test

import (
	"encoding/json"
	"strings"
	"testing"

	"cocon.xebi.io/internal/schema"
)

func TestValidator(t *testing.T) {
	v, err := schema.CompileValidator(json.RawMessage(`{"type":"object","required":["url"],"additionalProperties":false,"properties":{
		"url":{"type":"string","pattern":"^https?://","minLength":8},
		"method":{"enum":["GET","POST"]},
		"n":{"type":"integer","minimum":1,"maximum":10},
		"rate":{"type":"number","exclusiveMaximum":1},
		"tags":{"type":"array","items":{"type":"string"},"maxItems":2},
		"opt":{"type":["boolean","string"]},
		"x-hint":{"x-cocon-widget":"code","description":"annotations are ignored","default":1}}}`))
	if err != nil {
		t.Fatal(err)
	}
	ok := map[string]any{"url": "https://x.org", "method": "GET", "n": json.Number("3"), "rate": json.Number("0.5"), "tags": []any{"a"}, "opt": true}
	if p := v.Validate(ok, false); len(p) != 0 {
		t.Fatalf("valid params: %v", p)
	}
	bad := map[string]any{"method": "PUT", "n": json.Number("2.5"), "rate": json.Number("1"), "tags": []any{"a", json.Number("1"), "c"}, "opt": json.Number("1"), "extra": 1}
	var got []string
	for _, p := range v.Validate(bad, false) {
		got = append(got, p.Error())
	}
	want := []string{"url: is required", "extra: is not a known parameter (known: method, n, opt, rate, tags, url, x-hint)", "method: must be one of \"GET\", \"POST\"", "n: must be integer, got number",
		"opt: must be boolean or string, got number", "rate: must be less than 1", "tags: must have at most 2 items", "tags[1]: must be string, got number"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Save time: expressions are accepted wherever they appear; run time: the value is checked.
	dyn := map[string]any{"url": "{{ vars.base }}/x", "n": "{{ json.n }}", "tags": "{{ json.tags }}"}
	if p := v.Validate(dyn, true); len(p) != 0 {
		t.Errorf("lenient: %v", p)
	}
	if p := v.Validate(dyn, false); len(p) == 0 {
		t.Error("strict must reject unevaluated expressions")
	}
	if p := v.Property("n").Validate(json.Number("11"), false); len(p) != 1 || p[0].Message != "must be at most 10" {
		t.Errorf("property: %v", p)
	}
	if v.Property("nope") != nil || (*schema.Validator)(nil).Property("x") != nil {
		t.Error("unknown property must have no validator")
	}
}

func TestValidatorRejectsUnsupportedSchemas(t *testing.T) {
	for _, s := range []string{
		`{"type":"object","properties":{"a":{"oneOf":[{"type":"string"}]}}}`,
		`{"type":"thing"}`,
		`{"minimum":"1"}`,
		`{"pattern":"("}`,
		`{"properties":{"a":false}}`,
		`[]`,
	} {
		if _, err := schema.CompileValidator(json.RawMessage(s)); err == nil {
			t.Errorf("%s: expected error", s)
		}
	}
	if v, err := schema.CompileValidator(nil); err != nil || len(v.Validate(map[string]any{"a": 1}, false)) != 0 {
		t.Error("empty schema must accept anything")
	}
}
