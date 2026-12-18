// Package graph compiles a workflow definition into an immutable, analyzed
// graph (ENGINE.md §4.1): node index, per-port adjacency, deterministic
// topological order, loop bodies and scopes. A compiled Graph is safe for
// concurrent use and can be cached by version ID.
package graph

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"cocon.xebi.io/internal/expression"
	"cocon.xebi.io/internal/workflow"
)

// Graph is a compiled workflow version.
type Graph struct {
	Name string
	// Nodes in deterministic topological order (back-edges excluded); ties
	// are broken by node id, so the order of the nodes array does not change
	// execution (ADR 0022).
	Nodes    []*Node
	Triggers []*Node
	// Settings are the workflow settings (time zone, vars, …).
	Settings workflow.Settings
	// Warnings found during validation and compilation; they do not block execution.
	Warnings workflow.Issues
	byID     map[string]*Node
}

// Node returns the node with the given ID.
func (g *Graph) Node(id string) (*Node, bool) {
	n, ok := g.byID[id]
	return n, ok
}

// Node is a compiled node.
type Node struct {
	ID       string
	Name     string
	Type     workflow.TypeRef
	Kind     workflow.Kind
	Def      workflow.Node // copy of the definition node (params, credentials, settings)
	Order    int           // position in Graph.Nodes
	DefIndex int           // position in the definition's nodes array
	// In and Out map port names to edges, each in definition connection order
	// (fan-in concatenation order, ADR 0013).
	In  map[string][]*Edge
	Out map[string][]*Edge
	// Loop is the innermost enclosing Loop node, nil at top level. It defines
	// the node's iteration scope.
	Loop *Node
	// Body lists the loop body in topological order (only for Loop nodes).
	Body []*Node
	// RunAlways: run even with zero input items (type policy or alwaysRun setting).
	RunAlways bool
	// Depth is the number of enclosing loops (0 at top level).
	Depth int
	// Idempotent: safe to re-run after a crash (from the node type).
	Idempotent bool
	// Params are the compiled parameters (expressions compiled once per version).
	Params map[string]expression.Value
	// Refs are the nodes its expressions read through nodes["<id>"]: always
	// upstream, never Loop nodes, and in the same or an enclosing loop
	// scope (ADR 0045 step 0).
	Refs []*Node
}

// InBody reports whether n is inside the body of loop (at any nesting depth).
func (n *Node) InBody(loop *Node) bool {
	for l := n.Loop; l != nil; l = l.Loop {
		if l == loop {
			return true
		}
	}
	return false
}

// Edge is a compiled connection.
type Edge struct {
	From     *Node
	FromPort string
	To       *Node
	ToPort   string
	// Back marks a loop back-edge into a Loop node's continue port.
	Back  bool
	Index int // position in the definition's connections array
}

// Compile validates def and builds its Graph. On failure the error is a
// *workflow.ValidationError carrying all issues (errors and warnings).
func Compile(def *workflow.Definition, types workflow.TypeResolver) (*Graph, error) {
	issues := workflow.Validate(def, types)
	if issues.HasErrors() {
		return nil, issues.Err()
	}
	c := &compiler{g: &Graph{Name: def.Name, Settings: def.Settings, byID: make(map[string]*Node, len(def.Nodes))}}
	c.build(def, types)
	c.sort()
	if !c.issues.HasErrors() {
		c.loops()
		c.reachability()
	}
	if !c.issues.HasErrors() {
		c.nodeRefs()
	}
	issues = append(issues, c.issues...)
	if issues.HasErrors() {
		return nil, issues.Err()
	}
	c.g.Warnings = issues
	return c.g, nil
}

type compiler struct {
	g      *Graph
	nodes  []*Node // definition order
	edges  []*Edge
	issues workflow.Issues
}

func (c *compiler) fail(code, path, format string, args ...any) {
	c.issues = append(c.issues, workflow.Issue{Severity: workflow.SeverityError, Code: code, Path: path, Message: fmt.Sprintf(format, args...)})
}

func (c *compiler) warn(code, path, format string, args ...any) {
	c.issues = append(c.issues, workflow.Issue{Severity: workflow.SeverityWarning, Code: code, Path: path, Message: fmt.Sprintf(format, args...)})
}

func (c *compiler) build(def *workflow.Definition, types workflow.TypeResolver) {
	for i, dn := range def.Nodes {
		ref, _ := workflow.ParseTypeRef(dn.Type) // validated
		info, _ := types.Lookup(ref)
		n := &Node{
			ID: dn.ID, Name: dn.Name, Type: ref, Kind: info.Kind, Def: dn, DefIndex: i,
			RunAlways:  info.RunAlways || dn.Settings.AlwaysRun || info.Kind == workflow.KindLoop,
			Idempotent: info.Idempotent,
			In:         map[string][]*Edge{}, Out: map[string][]*Edge{},
		}
		n.Params = make(map[string]expression.Value, len(dn.Params))
		for _, name := range slices.Sorted(maps.Keys(dn.Params)) {
			compiled, err := expression.Compile(dn.Params[name], expression.Options{Timezone: def.Settings.Timezone})
			if err != nil { // validation checked the syntax already
				c.fail(workflow.CodeExpression, fmt.Sprintf("nodes[%d].params.%s", i, name), "%v", err)
				continue
			}
			n.Params[name] = compiled
		}
		c.nodes = append(c.nodes, n)
		c.g.byID[n.ID] = n
		if n.Kind == workflow.KindTrigger {
			c.g.Triggers = append(c.g.Triggers, n)
		}
	}
	for i, dc := range def.Connections {
		from, to := c.g.byID[dc.From], c.g.byID[dc.To]
		e := &Edge{
			From: from, FromPort: dc.FromPort, To: to, ToPort: dc.ToPort, Index: i,
			Back: to.Kind == workflow.KindLoop && dc.ToPort == workflow.PortContinue,
		}
		c.edges = append(c.edges, e)
		from.Out[e.FromPort] = append(from.Out[e.FromPort], e)
		to.In[e.ToPort] = append(to.In[e.ToPort], e)
	}
}

// sort orders nodes topologically over forward edges (Kahn), picking the
// lowest node id among ready nodes for determinism.
func (c *compiler) sort() {
	indeg := make(map[*Node]int, len(c.nodes))
	for _, e := range c.edges {
		if !e.Back {
			indeg[e.To]++
		}
	}
	var ready []*Node
	for _, n := range c.nodes {
		if indeg[n] == 0 {
			ready = append(ready, n)
		}
	}
	for len(ready) > 0 {
		slices.SortFunc(ready, func(a, b *Node) int { return strings.Compare(a.ID, b.ID) })
		n := ready[0]
		ready = ready[1:]
		n.Order = len(c.g.Nodes)
		c.g.Nodes = append(c.g.Nodes, n)
		for _, e := range forwardOut(n) {
			if indeg[e.To]--; indeg[e.To] == 0 {
				ready = append(ready, e.To)
			}
		}
	}
	if len(c.g.Nodes) < len(c.nodes) {
		var stuck []string
		for _, n := range c.nodes {
			if indeg[n] > 0 {
				stuck = append(stuck, n.ID)
			}
		}
		c.fail(workflow.CodeCycle, "connections",
			"cycle detected involving nodes %s; repeat work with a Loop node (connect back into its %q input)",
			strings.Join(stuck, ", "), workflow.PortContinue)
	}
}

func forwardOut(n *Node) []*Edge {
	var out []*Edge
	for _, port := range sortedKeys(n.Out) {
		for _, e := range n.Out[port] {
			if !e.Back {
				out = append(out, e)
			}
		}
	}
	return out
}

// reach returns all nodes reachable over forward edges from the given edges.
func reach(start []*Edge) map[*Node]bool {
	seen := map[*Node]bool{}
	stack := make([]*Node, 0, len(start))
	for _, e := range start {
		if !e.Back && !seen[e.To] {
			seen[e.To] = true
			stack = append(stack, e.To)
		}
	}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, e := range forwardOut(n) {
			if !seen[e.To] {
				seen[e.To] = true
				stack = append(stack, e.To)
			}
		}
	}
	return seen
}

// loops resolves loop bodies and scopes and validates them (ENGINE.md §4.5).
func (c *compiler) loops() {
	bodies := map[*Node]map[*Node]bool{}
	var loops []*Node
	for _, n := range c.g.Nodes {
		if n.Kind != workflow.KindLoop {
			continue
		}
		loops = append(loops, n)
		body := reach(n.Out[workflow.PortLoop])
		bodies[n] = body
		path := fmt.Sprintf("nodes[%d]", n.DefIndex)

		if len(n.Out[workflow.PortLoop]) == 0 {
			c.warn(workflow.CodeLoopBody, path, "loop %q has nothing connected to its %q output", n.Name, workflow.PortLoop)
		} else if len(n.In[workflow.PortContinue]) == 0 {
			c.warn(workflow.CodeLoopBody, path, "loop %q body never connects back to %q; %q will emit no items", n.Name, workflow.PortContinue, workflow.PortDone)
		}
		after := reach(n.Out[workflow.PortDone])
		for _, b := range c.g.Nodes {
			if body[b] && after[b] {
				c.fail(workflow.CodeLoopBody, fmt.Sprintf("nodes[%d]", b.DefIndex),
					"node %q is inside the body of loop %q and also after its %q output; it would run in two scopes", b.Name, n.Name, workflow.PortDone)
			}
		}
	}
	if c.issues.HasErrors() {
		return
	}

	// Bodies must be disjoint or properly nested.
	for i, a := range loops {
		for _, b := range loops[i+1:] {
			if !overlaps(bodies[a], bodies[b]) {
				continue
			}
			if !nested(a, b, bodies) && !nested(b, a, bodies) {
				c.fail(workflow.CodeLoopBody, fmt.Sprintf("nodes[%d]", b.DefIndex),
					"bodies of loops %q and %q overlap without nesting", a.Name, b.Name)
			}
		}
	}
	if c.issues.HasErrors() {
		return
	}

	// Innermost enclosing loop = the containing loop with the smallest body.
	for _, n := range c.g.Nodes {
		for _, l := range loops {
			if bodies[l][n] && (n.Loop == nil || len(bodies[l]) < len(bodies[n.Loop])) {
				n.Loop = l
			}
		}
	}
	for _, n := range c.g.Nodes {
		for l := n.Loop; l != nil; l = l.Loop {
			n.Depth++
		}
	}
	for _, l := range loops {
		for _, n := range c.g.Nodes {
			if bodies[l][n] {
				l.Body = append(l.Body, n)
			}
		}
	}

	// A back-edge must come from the loop's own scope: inner loops are left via their done output.
	for _, e := range c.edges {
		if e.Back && e.From.Loop != e.To {
			c.fail(workflow.CodeLoopBody, fmt.Sprintf("connections[%d]", e.Index),
				"connection into %q of loop %q must come from that loop's own body (not from outside or a nested loop)", workflow.PortContinue, e.To.Name)
		}
	}
}

func overlaps(a, b map[*Node]bool) bool {
	for n := range a {
		if b[n] {
			return true
		}
	}
	return false
}

// nested reports whether loop inner (and its whole body) lies within outer's body.
func nested(outer, inner *Node, bodies map[*Node]map[*Node]bool) bool {
	if !bodies[outer][inner] {
		return false
	}
	for n := range bodies[inner] {
		if !bodies[outer][n] {
			return false
		}
	}
	return true
}

// nodeRefs resolves and checks nodes["<id>"] references.
func (c *compiler) nodeRefs() {
	downstream := map[*Node]map[*Node]bool{}
	for _, n := range c.nodes {
		ids := map[string]bool{}
		for _, v := range n.Params {
			for _, id := range expression.NodeRefs(v) {
				ids[id] = true
			}
		}
		path := fmt.Sprintf("nodes[%d].params", n.DefIndex)
		for _, id := range slices.Sorted(maps.Keys(ids)) {
			t, ok := c.g.byID[id]
			switch {
			case !ok:
				c.fail(workflow.CodeExpression, path, "nodes[%q]: no node with this id", id)
				continue
			case t == n:
				c.fail(workflow.CodeExpression, path, "nodes[%q] is the node itself; use json", id)
				continue
			case t.Kind == workflow.KindLoop:
				c.fail(workflow.CodeExpression, path, "nodes[%q] is a Loop node; reference the node before the loop instead", id)
				continue
			}
			if t.Loop != nil && !n.InBody(t.Loop) {
				c.fail(workflow.CodeExpression, path, "nodes[%q] is inside loop %q; reference it only from that loop's body", id, t.Loop.Name)
				continue
			}
			if downstream[t] == nil {
				var out []*Edge
				for _, port := range sortedKeys(t.Out) {
					out = append(out, t.Out[port]...)
				}
				downstream[t] = reach(out)
			}
			if !downstream[t][n] {
				c.fail(workflow.CodeExpression, path, "nodes[%q] does not run before %q (it must be upstream)", id, n.Name)
				continue
			}
			n.Refs = append(n.Refs, t)
		}
	}
}

func (c *compiler) reachability() {
	var start []*Edge
	for _, t := range c.g.Triggers {
		for _, port := range sortedKeys(t.Out) {
			start = append(start, t.Out[port]...)
		}
	}
	reached := reach(start)
	for _, n := range c.g.Nodes {
		if n.Kind != workflow.KindTrigger && !reached[n] {
			c.warn(workflow.CodeUnreachable, fmt.Sprintf("nodes[%d]", n.DefIndex), "node %q is not connected to any trigger and will never run", n.Name)
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
