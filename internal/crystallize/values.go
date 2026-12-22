package crystallize

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"cocon.xebi.io/internal/expression"
	"cocon.xebi.io/internal/workflow"
)

// source is a value that differs between traces and that later steps can
// read: a field of the workflow's input or of an earlier step's output.
type source struct {
	node string // StartID or a step
	// item is the item index, -1 when the node always emits one item.
	item int
	path string // accessor below json, e.g. .body.id
	keys []string
	// texts are the values as text templates render them; nil for objects,
	// arrays, null and booleans.
	texts []string
	kind  string
	// far sources (HTTP headers) are only used when nothing else matches.
	far bool
}

// Bounds of what is indexed per node.
const (
	maxSourceItems  = 5
	maxSourceValues = 2000
	maxInputs       = 2 // new inputs one text may add before it becomes one input
)

type valueCtx struct {
	node  string
	first bool // the first step: what differs is the workflow's input
	// data values are recorded items: "{{" in them is text.
	data bool
	// env is the item an agent's own expressions saw in a trace.
	env func(t int) (map[string]any, bool)
}

// value explains one value across the traces and returns what the draft
// holds in its place.
func (b *builder) value(ctx valueCtx, path string, vals []any) any {
	if allEqual(vals) {
		b.param(ctx, path, KindLiteral, "")
		if ctx.data {
			return escape(vals[0])
		}
		return vals[0]
	}
	if !ctx.data && slices.ContainsFunc(vals, hasExpression) {
		// The agent wrote other expressions each time: compare their values.
		out := make([]any, len(vals))
		for t, v := range vals {
			item, ok := ctx.env(t)
			if ok {
				out[t], ok = evaluate(v, expression.Env{JSON: normalized(item)})
			}
			if !ok {
				b.unexplained(ctx.node, path, "the traces use different expressions here; the draft keeps the newest one")
				b.param(ctx, path, KindLiteral, "")
				return vals[0]
			}
		}
		ctx.data = true
		return b.value(ctx, path, out)
	}
	ctx.data = true // what follows are recorded values
	if e, kind, ok := b.match(vals); ok {
		b.param(ctx, path, kind, e)
		return e
	}
	if ms, ok := all[map[string]any](vals); ok && sameKeys(ms) {
		out := map[string]any{}
		for _, k := range slices.Sorted(maps.Keys(ms[0])) {
			out[k] = b.value(ctx, path+accessor(k), column(ms, k))
		}
		return out
	}
	if ls, ok := all[[]any](vals); ok && !slices.ContainsFunc(ls, func(l []any) bool { return len(l) != len(ls[0]) }) {
		out := make([]any, len(ls[0]))
		for i := range out {
			elems := make([]any, len(ls))
			for t := range ls {
				elems[t] = ls[t][i]
			}
			out[i] = b.value(ctx, fmt.Sprintf("%s[%d]", path, i), elems)
		}
		return out
	}
	if ss, ok := all[string](vals); ok {
		if s, kind, ok := b.template(ctx, path, ss); ok {
			b.param(ctx, path, kind, s)
			return s
		}
	}
	return b.newInput(ctx, path, lastName(path), vals)
}

func (b *builder) param(ctx valueCtx, path, kind, expr string) {
	b.p.Report.Params = append(b.p.Report.Params, Param{NodeID: ctx.node, Path: path, Kind: kind, Expression: expr})
}

// newInput adds a field to the workflow's input and returns the expression
// that reads it.
func (b *builder) newInput(ctx valueCtx, path, hint string, vals []any) string {
	name := b.addInput(ctx, path, hint, vals)
	e := "{{ " + b.ref(source{node: StartID, item: -1, path: accessor(name)}) + " }}"
	b.param(ctx, path, KindInput, e)
	return e
}

func (b *builder) addInput(ctx valueCtx, path, hint string, vals []any) string {
	taken := b.inputNames()
	name := hint
	for n := 2; taken[name]; n++ {
		name = hint + strconv.Itoa(n)
	}
	for t, v := range vals {
		if b.inputs[t] == nil {
			b.inputs[t] = map[string]any{}
		}
		b.inputs[t][name] = v
	}
	b.index(StartID, -1, KindInput, accessor(name), vals, new(int))
	if !ctx.first {
		b.unexplained(ctx.node, path, fmt.Sprintf(
			"differs between traces and matches no earlier output, so it became the workflow input %q; if you computed it from earlier results, compute it in a Set or Code node instead", name))
	}
	return name
}

// addInputSources makes the fields of the first call's input readable.
func (b *builder) addInputSources() {
	for name := range b.inputNames() {
		if vals := column(b.inputs, name); has(b.inputs, name) {
			b.index(StartID, -1, KindInput, accessor(name), vals, new(int))
		}
	}
	b.sortSources()
}

// addSources makes the output of node n readable by later steps.
func (b *builder) addSources(id string, n int) {
	bn := b.nodes[n]
	least := len(bn.items[0])
	for _, items := range bn.items {
		least = min(least, len(items))
	}
	budget := 0
	for i := range min(least, maxSourceItems) {
		at := i
		if bn.single() {
			at = -1
		}
		vals := make([]any, len(b.traces))
		for t := range vals {
			vals[t] = bn.items[t][i]
		}
		b.index(id, at, KindReference, "", vals, &budget)
	}
	b.sortSources()
}

// index adds vals and everything inside it that all traces have.
func (b *builder) index(node string, item int, kind, path string, vals []any, budget *int) {
	if *budget++; *budget > maxSourceValues || allEqual(vals) {
		return
	}
	if ms, ok := all[map[string]any](vals); ok {
		for _, k := range slices.Sorted(maps.Keys(ms[0])) {
			if has(ms, k) {
				b.index(node, item, kind, path+accessor(k), column(ms, k), budget)
			}
		}
	}
	if ls, ok := all[[]any](vals); ok {
		least := len(ls[0])
		for _, l := range ls {
			least = min(least, len(l))
		}
		for i := range min(least, maxSourceItems) {
			elems := make([]any, len(ls))
			for t := range ls {
				elems[t] = ls[t][i]
			}
			b.index(node, item, kind, fmt.Sprintf("%s[%d]", path, i), elems, budget)
		}
	}
	s := source{node: node, item: item, path: path, kind: kind, keys: make([]string, len(vals)), far: strings.HasPrefix(path, ".headers")}
	texts := make([]string, len(vals))
	for t, v := range vals {
		switch v.(type) {
		case nil, bool:
			return // too likely to match by chance
		case map[string]any, []any:
			texts = nil
		default:
			if texts != nil {
				texts[t] = expression.Stringify(expression.Normalize(v))
			}
		}
		s.keys[t] = key(v)
	}
	s.texts = texts
	b.sources = append(b.sources, s)
}

// sortSources puts the best source first: the workflow's input, then the
// nearest step, headers last.
func (b *builder) sortSources() {
	rank := map[string]int{StartID: -1 << 20}
	for i, n := range b.nodes {
		rank[n.node.ID] = -i
	}
	slices.SortStableFunc(b.sources, func(x, y source) int {
		if x.far != y.far {
			if x.far {
				return 1
			}
			return -1
		}
		return rank[x.node] - rank[y.node]
	})
}

// match finds a source with exactly these values, or, for texts, with
// values that render as them.
func (b *builder) match(vals []any) (expr, kind string, ok bool) {
	keys := make([]string, len(vals))
	for t, v := range vals {
		keys[t] = key(v)
	}
	for _, s := range b.sources {
		if slices.Equal(s.keys, keys) {
			return "{{ " + b.ref(s) + " }}", s.kind, true
		}
	}
	if ss, ok := all[string](vals); ok {
		if s, ok := b.matchText(ss); ok {
			return "{{ string(" + b.ref(s) + ") }}", s.kind, true
		}
	}
	return "", "", false
}

func (b *builder) matchText(texts []string) (source, bool) {
	if slices.Contains(texts, "") {
		return source{}, false
	}
	for _, s := range b.sources {
		if s.texts != nil && slices.Equal(s.texts, texts) {
			return s, true
		}
	}
	return source{}, false
}

// ref is the expression that reads a source from the next node.
func (b *builder) ref(s source) string {
	f := b.feeder()
	switch {
	case s.item < 0 && ((f == nil && s.node == StartID) || (f != nil && f.node.ID == s.node)):
		return "json" + s.path
	case s.item < 0:
		return "nodes[" + strconv.Quote(s.node) + "].json" + s.path
	}
	return fmt.Sprintf("nodes[%s].items[%d]%s", strconv.Quote(s.node), s.item, s.path)
}

// Texts are compared word by word; a word that matches nothing is split
// once more ("order:4711").
var (
	wordSeparators = regexp.MustCompile(`[\s/?&=#,;()"'<>\[\]{}|\\]+`)
	partSeparators = regexp.MustCompile(`[:@.!+%_-]+`)
)

// template explains texts that differ only in some words:
// "/orders/1/refund" → "/orders/{{ json.orderId }}/refund".
func (b *builder) template(ctx valueCtx, path string, texts []string) (string, string, bool) {
	words, seps, ok := splitAll(texts, wordSeparators)
	if !ok || len(words) == 1 && !b.partsMatch(words[0]) {
		return "", "", false
	}
	// A text in which much changes is one value, not a template.
	open := 0
	for _, w := range words {
		if !same(w) && !b.known(w) && !b.partsMatch(w) {
			open++
		}
	}
	if prose := strings.ContainsAny(strings.Join(seps, ""), " \n\t"); open > maxInputs || (prose && open > 1) {
		return "", "", false
	}
	var out strings.Builder
	kind := KindReference
	for i, w := range words {
		out.WriteString(escapeText(seps[i]))
		switch {
		case same(w):
			out.WriteString(escapeText(w[0]))
		case b.known(w):
			s, _ := b.matchText(w)
			if s.kind == KindInput {
				kind = KindInput
			}
			out.WriteString("{{ " + b.ref(s) + " }}")
		case b.partsMatch(w):
			parts, ps, _ := splitAll(w, partSeparators)
			for j, p := range parts {
				out.WriteString(escapeText(ps[j]))
				if same(p) {
					out.WriteString(escapeText(p[0]))
					continue
				}
				s, _ := b.matchText(p)
				if s.kind == KindInput {
					kind = KindInput
				}
				out.WriteString("{{ " + b.ref(s) + " }}")
			}
			out.WriteString(escapeText(ps[len(parts)]))
		default:
			vals := make([]any, len(w))
			for t := range w {
				vals[t] = w[t]
			}
			name := b.addInput(ctx, path, wordName(words, seps, i, lastName(path)), vals)
			kind = KindInput
			out.WriteString("{{ " + b.ref(source{node: StartID, item: -1, path: accessor(name)}) + " }}")
		}
	}
	out.WriteString(escapeText(seps[len(words)]))
	return out.String(), kind, true
}

func (b *builder) known(w []string) bool { _, ok := b.matchText(w); return ok }

// partsMatch: split once more, every part that differs is known.
func (b *builder) partsMatch(w []string) bool {
	parts, _, ok := splitAll(w, partSeparators)
	return ok && len(parts) > 1 && !slices.ContainsFunc(parts, func(p []string) bool { return !same(p) && !b.known(p) })
}

// splitAll cuts texts into words (per word, the text of each trace) and the
// separators around them, which must agree; seps has one more element than
// words.
func splitAll(texts []string, re *regexp.Regexp) (words [][]string, seps []string, ok bool) {
	for t, s := range texts {
		ws := re.Split(s, -1)
		ss := append(append([]string{""}, re.FindAllString(s, -1)...), "")
		if t == 0 {
			words, seps = make([][]string, len(ws)), ss
		} else if !slices.Equal(seps, ss) {
			return nil, nil, false
		}
		for i, w := range ws {
			words[i] = append(words[i], w)
		}
	}
	return words, seps, true
}

var identifier = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// wordName names a new input after what stands before it in the text:
// customer=… → customer, /orders/… → orderId.
func wordName(words [][]string, seps []string, i int, fallback string) string {
	if i == 0 || !same(words[i-1]) || !identifier.MatchString(words[i-1][0]) {
		return fallback
	}
	before := words[i-1][0]
	switch seps[i] {
	case "=":
		return before
	case "/":
		if len(before) > 3 {
			before = strings.TrimSuffix(before, "s")
		}
		return before + "Id"
	}
	return fallback
}

// lastName is the last field name of a value's path.
func lastName(path string) string {
	name := "value"
	for w := range strings.FieldsFuncSeq(path, func(r rune) bool { return strings.ContainsRune(`.[]"`, r) }) {
		if identifier.MatchString(w) {
			name = w
		}
	}
	return name
}

// Words that are operators or literals in expressions need the bracket form.
var reserved = []string{"not", "in", "and", "or", "matches", "contains", "startsWith", "endsWith", "let", "if", "else", "nil", "true", "false"}

func accessor(k string) string {
	if identifier.MatchString(k) && !slices.Contains(reserved, k) {
		return "." + k
	}
	return "[" + strconv.Quote(k) + "]"
}

// key identifies a value; equal values have equal keys (numbers by value).
func key(v any) string {
	b, err := workflow.CanonicalJSON(v)
	if err != nil {
		return fmt.Sprintf("!%T:%v", v, v)
	}
	return string(b)
}

func equal(a, b any) bool { return key(plain(a)) == key(plain(b)) }

// plain normalizes numbers, so that an evaluated 5 equals a recorded 5.0.
func plain(v any) any {
	raw, err := json.Marshal(expression.Normalize(v))
	if err != nil {
		return v
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // large integers stay exact
	var out any
	if dec.Decode(&out) != nil {
		return v
	}
	return out
}

func allEqual(vals []any) bool {
	k := key(vals[0])
	return !slices.ContainsFunc(vals[1:], func(v any) bool { return key(v) != k })
}

func same(w []string) bool {
	return !slices.ContainsFunc(w[1:], func(s string) bool { return s != w[0] })
}

// subset: every field of want is in got with an equal value.
func subset(want, got map[string]any) bool {
	for k, v := range want {
		if g, ok := got[k]; !ok || !equal(v, g) {
			return false
		}
	}
	return true
}

func all[T any](vals []any) ([]T, bool) {
	out := make([]T, len(vals))
	for i, v := range vals {
		t, ok := v.(T)
		if !ok {
			return nil, false
		}
		out[i] = t
	}
	return out, true
}

func sameKeys(ms []map[string]any) bool {
	return !slices.ContainsFunc(ms, func(m map[string]any) bool { return len(m) != len(ms[0]) || !hasAll(m, ms[0]) })
}

func hasAll(m, keys map[string]any) bool {
	for k := range keys {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}

func has(ms []map[string]any, k string) bool {
	return !slices.ContainsFunc(ms, func(m map[string]any) bool { _, ok := m[k]; return !ok })
}

func hasExpression(v any) bool {
	switch t := v.(type) {
	case string:
		return expression.HasExpression(t)
	case map[string]any:
		return slices.ContainsFunc(slices.Collect(maps.Values(t)), hasExpression)
	case []any:
		return slices.ContainsFunc(t, hasExpression)
	}
	return false
}

// escape keeps "{{" in recorded data from being read as an expression.
func escape(v any) any {
	switch t := v.(type) {
	case string:
		return escapeText(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = escape(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = escape(x)
		}
		return out
	}
	return v
}

func escapeText(s string) string { return strings.ReplaceAll(s, "{{", `{{ "{{" }}`) }
