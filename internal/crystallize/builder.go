package crystallize

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"cocon.xebi.io/internal/expression"
	"cocon.xebi.io/internal/workflow"
)

// built is a node of the draft with what it emitted in each trace.
type built struct {
	node workflow.Node
	// call is the index of the call it stands for, -1 for helper nodes.
	call int
	port string // the port its output leaves on
	// items are the items on port, per trace.
	items [][]map[string]any
}

func (n *built) pinned(t Trace) bool { return n.call >= 0 && t.Calls[n.call].SideEffects }

// single: exactly one item in every trace.
func (n *built) single() bool {
	return !slices.ContainsFunc(n.items, func(i []map[string]any) bool { return len(i) != 1 })
}

// builder makes the draft of one group of traces. Values are always lists
// with one entry per trace.
type builder struct {
	p      *Proposal
	traces []Trace
	nodes  []*built // without the trigger
	// inputs is the trigger item of each trace.
	inputs  []map[string]any
	sources []source
}

func (b *builder) inputNames() map[string]bool {
	out := map[string]bool{}
	for _, in := range b.inputs {
		for k := range in {
			out[k] = true
		}
	}
	return out
}

// feeder is the node whose items the next node gets (nil: the trigger).
func (b *builder) feeder() *built {
	if len(b.nodes) == 0 {
		return nil
	}
	return b.nodes[len(b.nodes)-1]
}

// fedOne reports whether the next node gets exactly one item.
func (b *builder) fedOne() bool { f := b.feeder(); return f == nil || f.single() }

func (b *builder) build() {
	for i := range b.traces[0].Calls {
		b.step(i)
	}
	def := &workflow.Definition{SchemaVersion: workflow.SchemaVersion, Name: title(b.p.Task),
		Nodes: []workflow.Node{{ID: StartID, Type: "core.manualTrigger@1", Name: "Start"}}, Connections: []workflow.Connection{}}
	from, port := StartID, workflow.PortMain
	for _, n := range b.nodes {
		def.Nodes = append(def.Nodes, n.node)
		def.Connections = append(def.Connections, workflow.Connection{From: from, FromPort: port, To: n.node.ID, ToPort: workflow.PortMain})
		from, port = n.node.ID, n.port
	}
	b.p.Definition = def
	b.verify()
}

// calls returns call i of every trace.
func (b *builder) calls(i int) []Call {
	out := make([]Call, len(b.traces))
	for t := range b.traces {
		out[t] = b.traces[t].Calls[i]
	}
	return out
}

func (b *builder) step(i int) {
	calls := b.calls(i)
	id := fmt.Sprintf("step%d", i+1)
	b.feed(i, id, calls)

	params := make([]map[string]any, len(calls))
	for t, c := range calls {
		params[t] = c.Params
	}
	ctx := valueCtx{node: id, first: i == 0, env: func(t int) (map[string]any, bool) {
		if len(calls[t].Input) != 1 {
			return nil, false
		}
		return calls[t].Input[0], true
	}}
	n := workflow.Node{ID: id, Type: calls[0].Type, Name: fmt.Sprintf("%d. %s", i+1, calls[0].Type)}
	if len(calls[0].Credentials) > 0 {
		n.Credentials = map[string]workflow.CredentialRef{}
		for slot, name := range calls[0].Credentials {
			n.Credentials[slot] = workflow.CredentialRef{Name: name}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(params[0])) {
		if n.Params == nil {
			n.Params = map[string]any{}
		}
		n.Params[name] = b.value(ctx, name, column(params, name))
	}
	b.add(n, i, outPort(calls), func(t int) []map[string]any { return calls[t].Outputs[outPort(calls)] })
	b.addSources(id, len(b.nodes)-1)
}

// outPort is the port the linear draft goes on from: main, or the port the
// node chose (the same in all traces, see Call.shape).
func outPort(calls []Call) string {
	for _, port := range slices.Sorted(maps.Keys(calls[0].Outputs)) {
		if port != workflow.PortMain && port != workflow.PortError && len(calls[0].Outputs[port]) > 0 {
			return port
		}
	}
	return workflow.PortMain
}

func (b *builder) add(n workflow.Node, call int, port string, items func(t int) []map[string]any) {
	bn := &built{node: n, call: call, port: port, items: make([][]map[string]any, len(b.traces))}
	for t := range b.traces {
		bn.items[t] = items(t)
	}
	b.nodes = append(b.nodes, bn)
}

// feed makes sure that step i gets the items the agent gave it. In a trace
// every call has its own input; in a workflow a node gets what the node
// before it emitted. Where the two differ, helper nodes build the input.
func (b *builder) feed(i int, id string, calls []Call) {
	inputs := make([][]map[string]any, len(calls))
	one, none := true, true
	for t, c := range calls {
		inputs[t] = c.Input
		one = one && len(c.Input) == 1
		none = none && len(c.Input) == 1 && len(c.Input[0]) == 0
	}
	sideEffects := calls[0].SideEffects
	if i == 0 && one {
		// The first call's input is the workflow's input. A node that
		// passes its items on must not see the other input fields.
		for t := range calls {
			b.inputs[t] = maps.Clone(inputs[t][0])
		}
		b.addInputSources()
		if !sideEffects {
			b.setInput(id, inputs)
		}
		return
	}
	prev := b.feeder()
	if prev != nil {
		same, contained := true, one && prev.single()
		for t := range calls {
			same = same && equal(anyItems(inputs[t]), anyItems(prev.items[t]))
			contained = contained && subset(inputs[t][0], prev.items[t][0])
		}
		if same || (sideEffects && contained) {
			return
		}
	}
	if !b.fedOne() {
		// The node before emits several items or none, this one runs once.
		b.add(workflow.Node{ID: id + "-once", Type: "core.aggregate@1", Name: id + " once"}, -1, workflow.PortMain, func(t int) []map[string]any {
			return []map[string]any{{"items": anyItems(prev.items[t])}}
		})
	}
	switch {
	case none && sideEffects:
	case one:
		b.setInput(id, inputs)
	default:
		lists := make([]any, len(calls))
		for t := range calls {
			lists[t] = anyItems(inputs[t])
		}
		b.set(id, map[string][]any{"items": lists}, wrap("items", lists))
		b.add(workflow.Node{ID: id + "-items", Type: "core.splitOut@1", Name: id + " items", Params: map[string]any{"field": "items"}}, -1, workflow.PortMain,
			func(t int) []map[string]any { return inputs[t] })
	}
}

// setInput adds a Set node that emits the single input item of a step.
func (b *builder) setInput(id string, inputs [][]map[string]any) {
	fields, some := columns(inputs)
	if some {
		b.unexplained(id, "input", "the input has other fields in some traces; the draft builds only the common ones")
	}
	b.set(id, fields, inputs)
}

// set adds a Set node that emits one item with exactly these fields.
func (b *builder) set(step string, fields map[string][]any, items [][]map[string]any) {
	id := step + "-input"
	out := map[string]any{}
	ctx := valueCtx{node: id, first: len(b.nodes) == 0, data: true}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		out[name] = b.value(ctx, "fields"+accessor(name), fields[name])
	}
	b.add(workflow.Node{ID: id, Type: "core.set@1", Name: step + " input",
		Params: map[string]any{"fields": out, "keepOtherFields": false}}, -1, workflow.PortMain, func(t int) []map[string]any { return items[t] })
}

func (b *builder) unexplained(node, path, reason string) {
	b.p.Report.Unexplained = append(b.p.Report.Unexplained, Unexplained{NodeID: node, Path: path, Reason: reason})
}

// verify evaluates every generated expression against the recorded data of
// each trace: the draft must send what the agent sent. Fixtures cannot show
// this, because they pin the action nodes.
func (b *builder) verify() {
	nodes := make([]map[string]any, len(b.traces))
	fed := make([][]map[string]any, len(b.traces))
	for t := range b.traces {
		fed[t] = []map[string]any{orEmpty(b.inputs[t])}
		nodes[t] = map[string]any{StartID: nodeView(fed[t])}
	}
	for _, n := range b.nodes {
		for _, name := range slices.Sorted(maps.Keys(n.node.Params)) {
			if !b.generated(n.node.ID, name) {
				continue // the agent's own value, unchanged
			}
			for t := range b.traces {
				if !b.reproduces(n, name, t, fed[t], nodes[t]) {
					b.unexplained(n.node.ID, name, "the draft does not reproduce the value recorded in trace "+b.traces[t].ID.String())
					break
				}
			}
		}
		for t := range b.traces {
			fed[t] = n.items[t]
			nodes[t][n.node.ID] = nodeView(n.items[t])
		}
	}
}

// generated reports whether a parameter holds something other than the
// agent's own literal.
func (b *builder) generated(node, param string) bool {
	return slices.ContainsFunc(b.p.Report.Params, func(p Param) bool {
		return p.NodeID == node && p.Kind != KindLiteral && (p.Path == param || strings.HasPrefix(p.Path, param+".") || strings.HasPrefix(p.Path, param+"["))
	})
}

func (b *builder) reproduces(n *built, param string, t int, fed []map[string]any, nodes map[string]any) bool {
	var want any
	wantEnv := expression.Env{}
	if n.call >= 0 {
		c := b.traces[t].Calls[n.call]
		want = c.Params[param]
		if len(c.Input) > 0 {
			wantEnv.JSON = normalized(c.Input[0])
		}
		var ok bool
		if want, ok = evaluate(want, wantEnv); !ok {
			return true // the agent's own expression cannot be checked here
		}
	} else if want = any(map[string]any(n.items[t][0])); n.node.Type != "core.set@1" || param != "fields" {
		return true
	}
	env := expression.Env{Nodes: nodes}
	if len(fed) > 0 {
		env.JSON = normalized(fed[0])
	}
	got, ok := evaluate(n.node.Params[param], env)
	return ok && equal(got, want)
}

func evaluate(v any, env expression.Env) (any, bool) {
	c, err := expression.Compile(v, expression.Options{})
	if err != nil {
		return nil, false
	}
	out, err := c.Eval(env)
	return out, err == nil
}

// nodeView is nodes["<id>"] as the engine builds it.
func nodeView(items []map[string]any) map[string]any {
	all := make([]any, len(items))
	for i, it := range items {
		all[i] = normalized(it)
	}
	first := any(map[string]any{})
	if len(all) > 0 {
		first = all[0]
	}
	return map[string]any{"json": first, "items": all}
}

func normalized(m map[string]any) map[string]any {
	out, _ := expression.Normalize(orEmpty(m)).(map[string]any)
	return out
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func anyItems(items []map[string]any) []any {
	out := make([]any, len(items))
	for i, it := range items {
		out[i] = map[string]any(it)
	}
	return out
}

func wrap(field string, vals []any) [][]map[string]any {
	out := make([][]map[string]any, len(vals))
	for t, v := range vals {
		out[t] = []map[string]any{{field: v}}
	}
	return out
}

func column(ms []map[string]any, name string) []any {
	out := make([]any, len(ms))
	for i, m := range ms {
		out[i] = m[name]
	}
	return out
}

// columns turns the single item of every trace into values per field that
// all traces have; it reports whether some have further fields.
func columns(inputs [][]map[string]any) (map[string][]any, bool) {
	first := make([]map[string]any, len(inputs))
	count := map[string]int{}
	for t, items := range inputs {
		first[t] = items[0]
		for k := range items[0] {
			count[k]++
		}
	}
	out := map[string][]any{}
	for k, n := range count {
		if n == len(inputs) {
			out[k] = column(first, k)
		}
	}
	return out, len(out) < len(count)
}

func title(task string) string {
	s := strings.TrimSpace(strings.Map(func(r rune) rune {
		if strings.ContainsRune("-_./", r) {
			return ' '
		}
		return r
	}, task))
	if s == "" {
		return task
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
