// Package expression compiles and evaluates parameter expressions
// (ADR 0007, ADR 0016). A string parameter may contain {{ … }} segments
// written in expr-lang. A string that is exactly one segment evaluates to the
// expression's value (any type); otherwise segments are rendered as text and
// concatenated. Maps and arrays are walked recursively.
package expression

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/vm"
)

// Variables available in every expression. Keep in sync with Env.Map and the
// docs (ENGINE.md §6.4).
var variables = map[string]any{
	"json":      map[string]any{},
	"item":      map[string]any{},
	"vars":      map[string]any{},
	"execution": map[string]any{},
}

// maxNodes bounds the size of one expression's syntax tree.
const maxNodes = 2000

// Env is the evaluation context for one item.
type Env struct {
	JSON      map[string]any // current item, numbers normalized (see Normalize)
	Index     int            // index of the item in its input
	Vars      map[string]any // execution variables (immutable)
	Execution map[string]any // id, mode, startedAt
}

func (e Env) toMap() map[string]any {
	return map[string]any{
		"json":      orEmpty(e.JSON),
		"item":      map[string]any{"index": e.Index},
		"vars":      orEmpty(e.Vars),
		"execution": orEmpty(e.Execution),
	}
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// Options configure compilation.
type Options struct {
	Timezone string // IANA name for date functions; default UTC
}

// Value is a compiled parameter value.
type Value interface {
	// Eval returns the value for env. Literal values are returned unchanged.
	Eval(env Env) (any, error)
	// Dynamic reports whether the value contains an expression.
	Dynamic() bool
}

// Compile compiles a parameter value (as decoded from the definition). Errors
// name the path inside the value, e.g. `rules[1].condition`.
func Compile(v any, opts Options) (Value, error) {
	return compile(v, "", opts)
}

// Check reports syntax and name errors of every expression in v without
// keeping the result. Used by workflow validation.
func Check(v any) error {
	_, err := Compile(v, Options{})
	return err
}

// HasExpression reports whether s contains a {{ … }} segment.
func HasExpression(s string) bool { return strings.Contains(s, "{{") }

func compile(v any, path string, opts Options) (Value, error) {
	switch t := v.(type) {
	case string:
		if !HasExpression(t) {
			return literal{t}, nil
		}
		return compileString(t, path, opts)
	case map[string]any:
		m := mapValue{}
		for k, child := range t {
			c, err := compile(child, joinPath(path, k), opts)
			if err != nil {
				return nil, err
			}
			m[k] = c
		}
		if !anyDynamic(maps.Values(m)) {
			return literal{v}, nil
		}
		return m, nil
	case []any:
		s := make(sliceValue, len(t))
		dynamic := false
		for i, child := range t {
			c, err := compile(child, fmt.Sprintf("%s[%d]", path, i), opts)
			if err != nil {
				return nil, err
			}
			s[i] = c
			dynamic = dynamic || c.Dynamic()
		}
		if !dynamic {
			return literal{v}, nil
		}
		return s, nil
	default:
		return literal{v}, nil
	}
}

func anyDynamic(vals func(func(Value) bool)) bool {
	for v := range vals {
		if v.Dynamic() {
			return true
		}
	}
	return false
}

func joinPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// --- strings -----------------------------------------------------------------

type part struct {
	text string
	prog *vm.Program // nil for text parts
}

func compileString(s, path string, opts Options) (Value, error) {
	segs, err := split(s)
	if err != nil {
		return nil, pathErr(path, err)
	}
	parts := make([]part, len(segs))
	for i, seg := range segs {
		if !seg.expr {
			parts[i] = part{text: seg.text}
			continue
		}
		code := strings.TrimSpace(seg.text)
		if code == "" {
			return nil, pathErr(path, errors.New("empty expression {{ }}"))
		}
		prog, err := expr.Compile(code, compileOptions(opts)...)
		if err != nil {
			return nil, pathErr(path, fmt.Errorf("in {{ %s }}: %w", code, err))
		}
		parts[i] = part{prog: prog}
	}
	// Exactly one expression, possibly surrounded by whitespace: keep its type.
	if exprs, idx := countExpr(parts); exprs == 1 && onlySpaceAround(parts, idx) {
		return single{prog: parts[idx].prog, path: path}, nil
	}
	return template{parts: parts, path: path}, nil
}

func compileOptions(opts Options) []expr.Option {
	loc := time.UTC
	if opts.Timezone != "" {
		if l, err := time.LoadLocation(opts.Timezone); err == nil {
			loc = l
		}
	}
	// now() and date() use the workflow's time zone. They replace expr's
	// builtins: expr.Timezone breaks when a method is called on the result
	// (date(…).Format(…) fails with "time.Location, not string", v1.18.2).
	return []expr.Option{
		expr.Env(variables), expr.MaxNodes(maxNodes),
		expr.DisableBuiltin("now"), expr.DisableBuiltin("date"),
		expr.Function("now", func(...any) (any, error) { return time.Now().In(loc), nil }, new(func() time.Time)),
		expr.Function("date", func(args ...any) (any, error) { return parseDate(loc, args...) },
			new(func(any) time.Time), new(func(string, string) time.Time), new(func(string, string, string) time.Time)),
	}
}

// dateLayouts are tried in order when date() gets no layout.
var dateLayouts = []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02", "15:04:05", time.RFC1123, time.RFC1123Z, time.RFC822, time.RFC850}

// parseDate implements date(value), date(value, layout) and
// date(value, layout, timezone). Values without a zone are read in loc.
func parseDate(loc *time.Location, args ...any) (time.Time, error) {
	if len(args) == 3 {
		l, err := time.LoadLocation(fmt.Sprint(args[2]))
		if err != nil {
			return time.Time{}, fmt.Errorf("date: unknown time zone %v", args[2])
		}
		loc = l
	}
	switch v := args[0].(type) {
	case time.Time:
		return v.In(loc), nil
	case string:
		if len(args) >= 2 {
			return time.ParseInLocation(fmt.Sprint(args[1]), v, loc)
		}
		for _, layout := range dateLayouts {
			if t, err := time.ParseInLocation(layout, v, loc); err == nil {
				return t, nil
			}
		}
		return time.Time{}, fmt.Errorf("date: cannot parse %q", v)
	default:
		return time.Time{}, fmt.Errorf("date: expected a string or time, got %T", args[0])
	}
}

func countExpr(parts []part) (n, idx int) {
	for i, p := range parts {
		if p.prog != nil {
			n++
			idx = i
		}
	}
	return n, idx
}

func onlySpaceAround(parts []part, idx int) bool {
	for i, p := range parts {
		if i != idx && strings.TrimSpace(p.text) != "" {
			return false
		}
	}
	return true
}

type segment struct {
	text string
	expr bool
}

// split cuts s into text and {{ expression }} segments. Inside an
// expression, quoted strings and balanced braces (map literals) may contain
// "}}" without ending it.
func split(s string) ([]segment, error) {
	var segs []segment
	for {
		start := strings.Index(s, "{{")
		if start < 0 {
			if s != "" {
				segs = append(segs, segment{text: s})
			}
			return segs, nil
		}
		if start > 0 {
			segs = append(segs, segment{text: s[:start]})
		}
		end, err := exprEnd(s[start+2:])
		if err != nil {
			return nil, err
		}
		segs = append(segs, segment{text: s[start+2 : start+2+end], expr: true})
		s = s[start+2+end+2:]
	}
}

// exprEnd returns the index of the closing "}}" in s.
func exprEnd(s string) (int, error) {
	depth := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			switch {
			case c == '\\' && quote != '`':
				i++
			case c == quote:
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case '{':
			depth++
		case '}':
			if depth > 0 {
				depth--
				continue
			}
			if i+1 < len(s) && s[i+1] == '}' {
				return i, nil
			}
			return 0, errors.New(`unbalanced "}" in expression`)
		}
	}
	return 0, errors.New(`missing "}}"`)
}

func pathErr(path string, err error) error {
	if path == "" {
		return err
	}
	return fmt.Errorf("%s: %w", path, err)
}

// --- values ------------------------------------------------------------------

type literal struct{ v any }

func (l literal) Eval(Env) (any, error) { return l.v, nil }
func (literal) Dynamic() bool           { return false }

type single struct {
	prog *vm.Program
	path string
}

func (s single) Eval(env Env) (any, error) {
	v, err := expr.Run(s.prog, env.toMap())
	if err != nil {
		return nil, pathErr(s.path, err)
	}
	return v, nil
}
func (single) Dynamic() bool { return true }

type template struct {
	parts []part
	path  string
}

func (t template) Eval(env Env) (any, error) {
	var b strings.Builder
	m := env.toMap()
	for _, p := range t.parts {
		if p.prog == nil {
			b.WriteString(p.text)
			continue
		}
		v, err := expr.Run(p.prog, m)
		if err != nil {
			return nil, pathErr(t.path, err)
		}
		b.WriteString(Stringify(v))
	}
	return b.String(), nil
}
func (template) Dynamic() bool { return true }

type mapValue map[string]Value

func (m mapValue) Eval(env Env) (any, error) {
	out := make(map[string]any, len(m))
	for k, v := range m {
		r, err := v.Eval(env)
		if err != nil {
			return nil, err
		}
		out[k] = r
	}
	return out, nil
}
func (mapValue) Dynamic() bool { return true }

type sliceValue []Value

func (s sliceValue) Eval(env Env) (any, error) {
	out := make([]any, len(s))
	for i, v := range s {
		r, err := v.Eval(env)
		if err != nil {
			return nil, err
		}
		out[i] = r
	}
	return out, nil
}
func (sliceValue) Dynamic() bool { return true }

// Stringify renders a value inside a text template: nil → "", strings as is,
// numbers and booleans in their shortest form, everything else as JSON.
func Stringify(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	case fmt.Stringer:
		return t.String()
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// Normalize converts json.Number values (as decoded by sdk.DecodeJSON) into
// numbers expressions can compute with: int when the value is an integer that
// fits, float64 otherwise. Integers beyond int64 stay json.Number (exact,
// but only usable as text). It returns a converted copy; v is not modified.
func Normalize(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := strconv.ParseInt(string(t), 10, 64); err == nil {
			return int(i)
		}
		if strings.ContainsAny(string(t), ".eE") {
			if f, err := t.Float64(); err == nil {
				return f
			}
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = Normalize(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = Normalize(x)
		}
		return out
	default:
		return v
	}
}
