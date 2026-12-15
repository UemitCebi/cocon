package schema

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Validator checks values against a node type's parameter schema: a subset of
// JSON Schema 2020-12 (ADR 0022). Supported keywords: type, enum, const,
// required, properties, additionalProperties, items, minimum, maximum,
// exclusiveMinimum, exclusiveMaximum, minLength, maxLength, minItems,
// maxItems, pattern. Annotations (title, description, default, examples,
// $schema, $comment) and x-* extensions are ignored. Any other keyword is
// rejected when the schema is compiled, so a node author learns at startup
// that it would not be enforced.
type Validator struct {
	types      []string
	enum       []any
	constVal   *any
	required   []string
	properties map[string]*Validator
	additional *Validator // nil: allowed
	noExtra    bool       // additionalProperties: false
	items      *Validator
	min, max   *float64
	exMin      *float64
	exMax      *float64
	minLen     *int
	maxLen     *int
	minItems   *int
	maxItems   *int
	pattern    *regexp.Regexp
}

var annotations = []string{"title", "description", "default", "examples", "$schema", "$comment", "deprecated", "readOnly", "writeOnly"}

// CompileValidator compiles a parameter schema. An empty schema accepts anything.
func CompileValidator(raw json.RawMessage) (*Validator, error) {
	if len(raw) == 0 {
		return &Validator{}, nil
	}
	var m any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	return compileNode(m, "")
}

func compileNode(n any, path string) (*Validator, error) {
	switch t := n.(type) {
	case bool:
		if t {
			return &Validator{}, nil
		}
		return nil, fmt.Errorf("schema %s: false schemas are not supported", where(path))
	case map[string]any:
	default:
		return nil, fmt.Errorf("schema %s: must be an object", where(path))
	}
	m := n.(map[string]any)
	v := &Validator{}
	num := func(k string) (*float64, error) {
		x, ok := m[k].(float64)
		if !ok {
			return nil, fmt.Errorf("schema %s: %s must be a number", where(path), k)
		}
		return &x, nil
	}
	count := func(k string) (*int, error) {
		x, ok := m[k].(float64)
		if !ok || x < 0 || x != math.Trunc(x) {
			return nil, fmt.Errorf("schema %s: %s must be a non-negative integer", where(path), k)
		}
		i := int(x)
		return &i, nil
	}
	var err error
	for _, k := range slices.Sorted(maps.Keys(m)) {
		val := m[k]
		switch {
		case slices.Contains(annotations, k), strings.HasPrefix(k, "x-"):
		case k == "type":
			switch t := val.(type) {
			case string:
				v.types = []string{t}
			case []any:
				for _, x := range t {
					s, ok := x.(string)
					if !ok {
						return nil, fmt.Errorf("schema %s: type must be a string or an array of strings", where(path))
					}
					v.types = append(v.types, s)
				}
			default:
				return nil, fmt.Errorf("schema %s: type must be a string or an array of strings", where(path))
			}
			for _, t := range v.types {
				if !slices.Contains([]string{"null", "boolean", "string", "number", "integer", "object", "array"}, t) {
					return nil, fmt.Errorf("schema %s: unknown type %q", where(path), t)
				}
			}
		case k == "enum":
			e, ok := val.([]any)
			if !ok {
				return nil, fmt.Errorf("schema %s: enum must be an array", where(path))
			}
			v.enum = e
		case k == "const":
			c := val
			v.constVal = &c
		case k == "required":
			r, ok := val.([]any)
			if !ok {
				return nil, fmt.Errorf("schema %s: required must be an array", where(path))
			}
			for _, x := range r {
				s, ok := x.(string)
				if !ok {
					return nil, fmt.Errorf("schema %s: required must list strings", where(path))
				}
				v.required = append(v.required, s)
			}
		case k == "properties":
			props, ok := val.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("schema %s: properties must be an object", where(path))
			}
			v.properties = map[string]*Validator{}
			for name, p := range props {
				if v.properties[name], err = compileNode(p, join(path, name)); err != nil {
					return nil, err
				}
			}
		case k == "additionalProperties":
			if b, ok := val.(bool); ok {
				v.noExtra = !b
				continue
			}
			if v.additional, err = compileNode(val, join(path, "*")); err != nil {
				return nil, err
			}
		case k == "items":
			if v.items, err = compileNode(val, path+"[]"); err != nil {
				return nil, err
			}
		case k == "minimum":
			v.min, err = num(k)
		case k == "maximum":
			v.max, err = num(k)
		case k == "exclusiveMinimum":
			v.exMin, err = num(k)
		case k == "exclusiveMaximum":
			v.exMax, err = num(k)
		case k == "minLength":
			v.minLen, err = count(k)
		case k == "maxLength":
			v.maxLen, err = count(k)
		case k == "minItems":
			v.minItems, err = count(k)
		case k == "maxItems":
			v.maxItems, err = count(k)
		case k == "pattern":
			s, ok := val.(string)
			if !ok {
				return nil, fmt.Errorf("schema %s: pattern must be a string", where(path))
			}
			if v.pattern, err = regexp.Compile(s); err != nil {
				return nil, fmt.Errorf("schema %s: pattern: %w", where(path), err)
			}
		default:
			return nil, fmt.Errorf("schema %s: keyword %q is not supported", where(path), k)
		}
		if err != nil {
			return nil, err
		}
	}
	return v, nil
}

// Property returns the validator of a top-level property, or nil.
func (v *Validator) Property(name string) *Validator {
	if v == nil {
		return nil
	}
	if p, ok := v.properties[name]; ok {
		return p
	}
	return v.additional
}

// Problem is one violation; Path is relative to the validated value
// ("rules[1].output"; empty for the value itself).
type Problem struct {
	Path    string
	Message string
}

func (p Problem) Error() string {
	if p.Path == "" {
		return p.Message
	}
	return p.Path + ": " + p.Message
}

// Validate checks v. With lenient set (save time), a string containing an
// expression ({{ … }}) is accepted wherever it appears, because its value is
// only known when the node runs; the engine checks the evaluated value then.
// Numbers may be json.Number, int or float64.
func (v *Validator) Validate(value any, lenient bool) []Problem {
	var out []Problem
	v.validate(value, "", lenient, &out)
	return out
}

func (v *Validator) validate(value any, path string, lenient bool, out *[]Problem) {
	if v == nil {
		return
	}
	if s, ok := value.(string); ok && lenient && strings.Contains(s, "{{") {
		return
	}
	add := func(format string, args ...any) {
		*out = append(*out, Problem{Path: path, Message: fmt.Sprintf(format, args...)})
	}
	if len(v.types) > 0 && !slices.ContainsFunc(v.types, func(t string) bool { return hasType(value, t) }) {
		add("must be %s, got %s", strings.Join(v.types, " or "), typeOf(value))
		return
	}
	if v.enum != nil && !slices.ContainsFunc(v.enum, func(e any) bool { return equal(e, value) }) {
		add("must be one of %s", list(v.enum))
	}
	if v.constVal != nil && !equal(*v.constVal, value) {
		add("must be %s", list([]any{*v.constVal}))
	}
	switch t := value.(type) {
	case string:
		n := utf8.RuneCountInString(t)
		if v.minLen != nil && n < *v.minLen {
			add("must have at least %d characters", *v.minLen)
		}
		if v.maxLen != nil && n > *v.maxLen {
			add("must have at most %d characters", *v.maxLen)
		}
		if v.pattern != nil && !v.pattern.MatchString(t) {
			add("must match %s", v.pattern)
		}
	case map[string]any:
		for _, r := range v.required {
			if _, ok := t[r]; !ok {
				*out = append(*out, Problem{Path: join(path, r), Message: "is required"})
			}
		}
		for _, k := range slices.Sorted(maps.Keys(t)) {
			p, ok := v.properties[k]
			switch {
			case ok:
				p.validate(t[k], join(path, k), lenient, out)
			case v.noExtra:
				*out = append(*out, Problem{Path: join(path, k), Message: "is not a known parameter" + v.known()})
			case v.additional != nil:
				v.additional.validate(t[k], join(path, k), lenient, out)
			}
		}
	case []any:
		if v.minItems != nil && len(t) < *v.minItems {
			add("must have at least %d items", *v.minItems)
		}
		if v.maxItems != nil && len(t) > *v.maxItems {
			add("must have at most %d items", *v.maxItems)
		}
		for i, x := range t {
			v.items.validate(x, fmt.Sprintf("%s[%d]", path, i), lenient, out)
		}
	default:
		if f, ok := number(value); ok {
			if v.min != nil && f < *v.min {
				add("must be at least %s", num(*v.min))
			}
			if v.max != nil && f > *v.max {
				add("must be at most %s", num(*v.max))
			}
			if v.exMin != nil && f <= *v.exMin {
				add("must be greater than %s", num(*v.exMin))
			}
			if v.exMax != nil && f >= *v.exMax {
				add("must be less than %s", num(*v.exMax))
			}
		}
	}
}

// known lists the declared properties for an unknown-parameter problem, so
// an author (often an agent) sees the right name without another lookup.
func (v *Validator) known() string {
	if len(v.properties) == 0 {
		return ""
	}
	names := slices.Sorted(maps.Keys(v.properties))
	if len(names) > 30 {
		names = append(names[:30], "…")
	}
	return " (known: " + strings.Join(names, ", ") + ")"
}

func number(v any) (float64, bool) {
	switch t := v.(type) {
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case float64:
		return t, true
	}
	return 0, false
}

func hasType(v any, t string) bool {
	switch t {
	case "null":
		return v == nil
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "number":
		_, ok := number(v)
		return ok
	case "integer":
		switch n := v.(type) {
		case int, int64:
			return true
		case json.Number:
			if _, err := strconv.ParseInt(string(n), 10, 64); err == nil {
				return true
			}
			f, err := n.Float64()
			return err == nil && f == math.Trunc(f)
		case float64:
			return n == math.Trunc(n)
		}
		return false
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	}
	return false
}

func typeOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	}
	if _, ok := number(v); ok {
		return "number"
	}
	return fmt.Sprintf("%T", v)
}

// equal compares JSON values, numbers by value.
func equal(a, b any) bool {
	if x, ok := number(a); ok {
		y, ok := number(b)
		return ok && x == y
	}
	ja, err1 := json.Marshal(a)
	jb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(ja) == string(jb)
}

func list(vals []any) string {
	parts := make([]string, len(vals))
	for i, x := range vals {
		b, _ := json.Marshal(x)
		parts[i] = string(b)
	}
	return strings.Join(parts, ", ")
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func where(path string) string {
	if path == "" {
		return "(root)"
	}
	return path
}

// num formats a bound without exponent notation (31622400, not 3.16224e+07).
func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
