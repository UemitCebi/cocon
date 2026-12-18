package graph_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/internal/workflow/workflowtest"
)

func compile(t *testing.T, nodes []string, edges ...string) *graph.Graph {
	t.Helper()
	g, err := graph.Compile(workflowtest.Def(nodes, edges...), workflowtest.Types())
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return g
}

func compileErr(t *testing.T, code string, nodes []string, edges ...string) workflow.Issues {
	t.Helper()
	_, err := graph.Compile(workflowtest.Def(nodes, edges...), workflowtest.Types())
	var ve *workflow.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("expected validation error with %s, got %v", code, err)
	}
	for _, i := range ve.Issues {
		if i.Code == code && i.Severity == workflow.SeverityError {
			return ve.Issues
		}
	}
	t.Fatalf("expected %s error, got %v", code, ve.Issues)
	return nil
}

func ids(ns []*graph.Node) string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = n.ID
	}
	return strings.Join(out, ",")
}

func TestTopologicalOrderIsDeterministic(t *testing.T) {
	// Definition order deliberately differs from data flow.
	g := compile(t, []string{"m:merge", "b:set", "a:set", "i:if", "t:trigger"},
		"t.main>i.main", "i.true>a.main", "i.false>b.main", "a.main>m.input1", "b.main>m.input2")
	if got := ids(g.Nodes); got != "t,i,a,b,m" {
		t.Errorf("order = %s, want t,i,a,b,m (ties by node id)", got)
	}
	// The order of the nodes array does not matter (ADR 0022).
	g2 := compile(t, []string{"t:trigger", "a:set", "i:if", "m:merge", "b:set"},
		"t.main>i.main", "i.true>a.main", "i.false>b.main", "a.main>m.input1", "b.main>m.input2")
	if ids(g2.Nodes) != ids(g.Nodes) {
		t.Errorf("order depends on the nodes array: %s vs %s", ids(g2.Nodes), ids(g.Nodes))
	}
	for i, n := range g.Nodes {
		if n.Order != i {
			t.Errorf("node %s Order=%d, want %d", n.ID, n.Order, i)
		}
	}
	if ids(g.Triggers) != "t" {
		t.Errorf("triggers = %s", ids(g.Triggers))
	}
	if len(g.Warnings) != 0 {
		t.Errorf("unexpected warnings %v", g.Warnings)
	}
}

func TestFanInKeepsConnectionOrder(t *testing.T) {
	g := compile(t, []string{"t:trigger", "a:set", "b:set", "c:set", "z:noop"},
		"t.main>a.main", "t.main>b.main", "t.main>c.main",
		"c.main>z.main", "a.main>z.main", "b.main>z.main")
	z, _ := g.Node("z")
	var from []string
	for _, e := range z.In[workflow.PortMain] {
		from = append(from, e.From.ID)
	}
	if got := strings.Join(from, ","); got != "c,a,b" {
		t.Errorf("fan-in order = %s, want c,a,b (connection order, ADR 0013)", got)
	}
}

func TestCycleRejected(t *testing.T) {
	issues := compileErr(t, workflow.CodeCycle, []string{"t:trigger", "a:set", "b:set"},
		"t.main>a.main", "a.main>b.main", "b.main>a.main")
	if !strings.Contains(issues[0].Message, "a, b") {
		t.Errorf("message should name the cycle nodes: %s", issues[0].Message)
	}
}

func TestLoop(t *testing.T) {
	g := compile(t, []string{"t:trigger", "l:loop", "x:http", "y:set", "after:noop"},
		"t.main>l.main", "l.loop>x.main", "x.main>y.main", "y.main>l.continue", "l.done>after.main")

	if got := ids(g.Nodes); got != "t,l,after,x,y" {
		t.Errorf("order = %s", got)
	}
	l, _ := g.Node("l")
	if ids(l.Body) != "x,y" {
		t.Errorf("body = %s, want x,y", ids(l.Body))
	}
	for id, want := range map[string]*graph.Node{"t": nil, "l": nil, "x": l, "y": l, "after": nil} {
		n, _ := g.Node(id)
		if n.Loop != want {
			t.Errorf("%s.Loop = %v, want %v", id, n.Loop, want)
		}
	}
	back := l.In[workflow.PortContinue]
	if len(back) != 1 || !back[0].Back || back[0].From.ID != "y" {
		t.Errorf("continue edges = %+v", back)
	}
}

func TestNestedLoops(t *testing.T) {
	g := compile(t, []string{"t:trigger", "outer:loop", "inner:loop", "work:set", "sum:set"},
		"t.main>outer.main",
		"outer.loop>inner.main",
		"inner.loop>work.main", "work.main>inner.continue",
		"inner.done>sum.main", "sum.main>outer.continue")
	outer, _ := g.Node("outer")
	inner, _ := g.Node("inner")
	work, _ := g.Node("work")
	sum, _ := g.Node("sum")
	if outer.Depth != 0 || inner.Depth != 1 || work.Depth != 2 || sum.Depth != 1 {
		t.Errorf("depths: outer=%d inner=%d work=%d sum=%d", outer.Depth, inner.Depth, work.Depth, sum.Depth)
	}
	if inner.Loop != outer || work.Loop != inner || sum.Loop != outer || outer.Loop != nil {
		t.Errorf("scopes wrong: inner.Loop=%v work.Loop=%v sum.Loop=%v", inner.Loop, work.Loop, sum.Loop)
	}
	if !work.InBody(outer) || !work.InBody(inner) || sum.InBody(inner) {
		t.Error("InBody wrong")
	}
	if ids(outer.Body) != "inner,sum,work" || ids(inner.Body) != "work" {
		t.Errorf("bodies: outer=%s inner=%s", ids(outer.Body), ids(inner.Body))
	}
}

func TestLoopErrors(t *testing.T) {
	t.Run("body node also after done", func(t *testing.T) {
		compileErr(t, workflow.CodeLoopBody, []string{"t:trigger", "l:loop", "x:set", "j:noop"},
			"t.main>l.main", "l.loop>x.main", "x.main>l.continue", "x.main>j.main", "l.done>j.main")
	})
	t.Run("continue from outside the body", func(t *testing.T) {
		compileErr(t, workflow.CodeLoopBody, []string{"t:trigger", "l:loop", "x:set", "o:set"},
			"t.main>l.main", "l.loop>x.main", "t.main>o.main", "o.main>l.continue")
	})
	t.Run("continue of outer loop from inner body", func(t *testing.T) {
		compileErr(t, workflow.CodeLoopBody, []string{"t:trigger", "outer:loop", "inner:loop", "w:set"},
			"t.main>outer.main", "outer.loop>inner.main", "inner.loop>w.main",
			"w.main>inner.continue", "w.main>outer.continue")
	})
	t.Run("overlapping bodies", func(t *testing.T) {
		compileErr(t, workflow.CodeLoopBody, []string{"t:trigger", "l1:loop", "l2:loop", "m:merge"},
			"t.main>l1.main", "t.main>l2.main", "l1.loop>m.input1", "l2.loop>m.input2",
			"m.main>l1.continue")
	})
}

func TestWarnings(t *testing.T) {
	g := compile(t, []string{"t:trigger", "a:set", "orphan:set", "l:loop", "x:set"},
		"t.main>a.main", "a.main>l.main", "l.loop>x.main")
	var codes []string
	for _, w := range g.Warnings {
		codes = append(codes, w.Code+"@"+w.Path)
	}
	slices.Sort(codes)
	want := []string{workflow.CodeLoopBody + "@nodes[3]", workflow.CodeUnreachable + "@nodes[2]"}
	if !slices.Equal(codes, want) {
		t.Errorf("warnings = %v, want %v", codes, want)
	}
}

func TestStructuralErrorsStopCompilation(t *testing.T) {
	compileErr(t, workflow.CodeUnknownType, []string{"t:trigger", "a:acme.thing@1"}, "t.main>a.main")
}

// TestNodeRefs (ADR 0045 step 0): nodes["<id>"] must name an upstream node
// that is not a Loop node and not inside a loop the referencing node is
// outside of.
func TestNodeRefs(t *testing.T) {
	nodes := []string{"t:trigger", "a:set", "l:loop", "x:set", "y:set", "after:noop", "side:noop", "t2:set"}
	edges := []string{"t.main>a.main", "a.main>l.main", "l.loop>x.main", "x.main>y.main", "y.main>l.continue", "l.done>after.main", "t.main>side.main", "t.main>t2.main"}
	build := func(id, expr string) *workflow.Definition {
		d := workflowtest.Def(nodes, edges...)
		for i := range d.Nodes {
			if d.Nodes[i].ID == id {
				d.Nodes[i].Params = map[string]any{"value": "{{ " + expr + " }}"}
			}
		}
		return d
	}
	g, err := graph.Compile(build("y", `nodes["t"].json.a + nodes.x.json.b + nodes["a"].json.c`), workflowtest.Types())
	if err != nil {
		t.Fatal(err)
	}
	if y, _ := g.Node("y"); ids(y.Refs) != "a,t,x" {
		t.Errorf("refs = %s", ids(y.Refs))
	}
	for _, c := range []struct{ node, expr, msg string }{
		{"a", `nodes["nope"].json`, `nodes["nope"]: no node with this id`},
		{"a", `nodes["a"].json`, "is the node itself"},
		{"x", `nodes["l"].json`, "is a Loop node"},
		{"a", `nodes["x"].json`, `is inside loop "l"`},
		{"t2", `nodes["a"].json`, "does not run before"},
		{"after", `nodes["side"].json`, "does not run before"},
		{"after", `nodes["y"].json`, `is inside loop "l"`},
	} {
		_, err := graph.Compile(build(c.node, c.expr), workflowtest.Types())
		if err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: %s: %v, want %q", c.node, c.expr, err, c.msg)
		}
	}
}
