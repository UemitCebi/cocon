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
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/vm"
)

// Variables available in every expression. Keep in sync with Env.Map and the
// docs (ENGINE.md §6.4).
var variables = map[string]any{
	"json":      map[string]any{},
	"item":      map[string]any{},
	"vars":      map[string]any{},
	"execution": map[string]any{},
	"state":     map[string]any{},
	"nodes":     map[string]any{},
}

// maxNodes bounds the size of one expression's syntax tree.
const maxNodes = 2000

// Env is the evaluation context for one item.
type Env struct {
	JSON      map[string]any // current item, numbers normalized (see Normalize)
	Index     int            // index of the item in its input
	Vars      map[string]any // execution variables (immutable)
	Execution map[string]any // id, mode, startedAt
	State     map[string]any // workflow state snapshot (ADR 0032)
	// Nodes holds, per referenced node ID, {"json": paired item, "items":
	// all items} (ADR 0045 step 0). The engine fills the IDs NodeRefs lists.
	Nodes map[string]any
	// Extra holds the values of Options.Extra names (declarative nodes,
	// ADR 0025); names not set are empty objects.
	Extra map[string]any
}

func (e Env) toMap() map[string]any {
	m := map[string]any{
		"json":      orEmpty(e.JSON),
		"item":      map[string]any{"index": e.Index},
		"vars":      orEmpty(e.Vars),
		"execution": orEmpty(e.Execution),
		"state":     orEmpty(e.State),
		"nodes":     orEmpty(e.Nodes),
	}
	for k, v := range e.Extra {
		if _, builtin := variables[k]; !builtin {
			m[k] = v
		}
	}
	return m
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
	// Extra names further top-level variables, filled from Env.Extra.
	// Workflow parameters never use it; declarative node templates do
	// (params, response; ADR 0025).
	Extra []string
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
		for _, k := range slices.Sorted(maps.Keys(t)) {
			child := t[k]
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
	refs []string    // node IDs read through nodes["…"]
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
		if err == nil {
			err = checkNoMethods(prog)
		}
		var refs []string
		if err == nil {
			refs, err = nodeRefs(prog)
		}
		if err != nil {
			return nil, pathErr(path, fmt.Errorf("in {{ %s }}: %w", code, err))
		}
		parts[i] = part{prog: prog, refs: refs}
	}
	// Exactly one expression, possibly surrounded by whitespace: keep its type.
	if exprs, idx := countExpr(parts); exprs == 1 && onlySpaceAround(parts, idx) {
		return single{prog: parts[idx].prog, path: path, refs: parts[idx].refs}, nil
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
	// Date functions use the workflow's time zone and replace expr's
	// builtins; duration() and timezone() return Go types and are disabled
	// (ADR 0022, dates.go).
	env := variables
	if len(opts.Extra) > 0 {
		env = maps.Clone(variables)
		for _, name := range opts.Extra {
			if _, builtin := variables[name]; !builtin {
				env[name] = map[string]any{}
			}
		}
	}
	return []expr.Option{
		expr.Env(env), expr.MaxNodes(maxNodes),
		expr.DisableBuiltin("now"), expr.DisableBuiltin("date"), expr.DisableBuiltin("duration"), expr.DisableBuiltin("timezone"),
		expr.Function("now", func(...any) (any, error) { return time.Now().In(loc), nil }, new(func() time.Time)),
		expr.Function("date", func(args ...any) (any, error) { return parseDate(loc, args...) },
			new(func(any) time.Time), new(func(string, string) time.Time), new(func(string, string, string) time.Time)),
		expr.Function("formatDate", func(args ...any) (any, error) { return formatDate(loc, args...) },
			new(func(any, string) string), new(func(any, string, string) string)),
		expr.Function("dateAdd", func(args ...any) (any, error) { return dateAdd(loc, args...) },
			new(func(any, any, string) time.Time)),
		expr.Function("dateDiff", func(args ...any) (any, error) { return dateDiff(loc, args...) },
			new(func(any, any, string) float64)),
	}
}

// methodVisitor finds method calls on values (now().Format(…), x.String()):
// they would tie stored workflows to Go's API (ADR 0022).
type methodVisitor struct{ name string }

func (v *methodVisitor) Visit(node *ast.Node) {
	if m, ok := (*node).(*ast.MemberNode); ok && m.Method && v.name == "" {
		v.name = "method"
		if s, ok := m.Property.(*ast.StringNode); ok {
			v.name = s.Value
		}
	}
}

// nodesVisitor collects nodes["<id>"] references. Every use of the name
// nodes must index it with a literal string, so the engine knows before a
// run which nodes an expression reads (ADR 0045 step 0).
type nodesVisitor struct {
	refs    map[string]bool
	indexed map[ast.Node]bool // identifiers used as nodes["…"]
	uses    int
}

func (v *nodesVisitor) Visit(node *ast.Node) {
	switch n := (*node).(type) {
	case *ast.MemberNode:
		if id, ok := n.Node.(*ast.IdentifierNode); ok && id.Value == "nodes" {
			if s, ok := n.Property.(*ast.StringNode); ok && !n.Method {
				v.refs[s.Value] = true
				v.indexed[id] = true
			}
		}
	case *ast.IdentifierNode:
		if n.Value == "nodes" {
			v.uses++
		}
	}
}

func nodeRefs(prog *vm.Program) ([]string, error) {
	v := &nodesVisitor{refs: map[string]bool{}, indexed: map[ast.Node]bool{}}
	node := prog.Node()
	ast.Walk(&node, v)
	if v.uses != len(v.indexed) {
		return nil, errors.New(`nodes must be indexed with a node id in quotes, e.g. nodes["fetch"].json`)
	}
	return slices.Sorted(maps.Keys(v.refs)), nil
}

// NodeRefs returns the node IDs a compiled value reads through
// nodes["<id>"], sorted and without duplicates.
func NodeRefs(v Value) []string {
	seen := map[string]bool{}
	var walk func(Value)
	walk = func(v Value) {
		switch t := v.(type) {
		case single:
			for _, r := range t.refs {
				seen[r] = true
			}
		case template:
			for _, p := range t.parts {
				for _, r := range p.refs {
					seen[r] = true
				}
			}
		case mapValue:
			for _, c := range t {
				walk(c)
			}
		case sliceValue:
			for _, c := range t {
				walk(c)
			}
		}
	}
	walk(v)
	return slices.Sorted(maps.Keys(seen))
}

func checkNoMethods(prog *vm.Program) error {
	v := &methodVisitor{}
	node := prog.Node()
	ast.Walk(&node, v)
	if v.name != "" {
		return fmt.Errorf("method calls are not supported (.%s()); use functions such as formatDate, dateAdd, dateDiff", v.name)
	}
	return nil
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
		if start > 0 && s[start-1] == '\\' {
			return nil, errors.New(`"\{{" is reserved; write {{ "{{" }} for a literal "{{"`)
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
		if c == '/' && i+1 < len(s) && (s[i+1] == '*' || s[i+1] == '/') {
			return 0, errors.New("comments are not allowed in expressions")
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
	refs []string
}

func (s single) Eval(env Env) (any, error) {
	v, err := expr.Run(s.prog, env.toMap())
	if err == nil {
		err = checkResult(v)
	}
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
		if err == nil {
			err = checkResult(v)
		}
		if err != nil {
			return nil, pathErr(t.path, err)
		}
		b.WriteString(Stringify(v))
	}
	return b.String(), nil
}
func (template) Dynamic() bool { return true }

// checkResult rejects values that have no JSON form: non-finite numbers
// (1/0) and durations (date − date; use dateDiff).
func checkResult(v any) error {
	switch t := v.(type) {
	case float64:
		if math.IsInf(t, 0) || math.IsNaN(t) {
			return fmt.Errorf("result is not a finite number (%v)", t)
		}
	case time.Duration:
		return errors.New("result is a duration; use dateDiff(from, to, unit)")
	case map[string]any:
		for _, x := range t {
			if err := checkResult(x); err != nil {
				return err
			}
		}
	case []any:
		for _, x := range t {
			if err := checkResult(x); err != nil {
				return err
			}
		}
	}
	return nil
}

type mapValue map[string]Value

// Eval evaluates entries in key order, so the first error is deterministic.
func (m mapValue) Eval(env Env) (any, error) {
	out := make(map[string]any, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		v := m[k]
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
	case time.Time:
		return t.Format(time.RFC3339Nano)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// Normalize converts json.Number values (as decoded by sdk.DecodeJSON) into
// numbers expressions can compute with: int when the value is an integer that
// fits, float64 otherwise. Integers beyond int64 become strings (exact, and
// they compare as text; ADR 0022). It returns a converted copy; v is not
// modified.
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
		return string(t)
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
