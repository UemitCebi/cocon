package runner_test

import (
	"encoding/json"
	"testing"
	"time"

	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store/storetest"
)

// TestNodesExpression (ADR 0045 step 0): nodes["<id>"].json is the item of
// an upstream node the current item came from, followed back through
// lineage across Set, Filter and Split Out; .items are all of its items;
// where lineage ends (a batch Code node that changes the count), the first
// item is used; node-level parameters see the first item too.
func TestNodesExpression(t *testing.T) {
	st := storetest.Setup(t)
	e := newEnv(t, st, 2, runner.WorkerConfig{Lease: 2 * time.Second, PollInterval: 50 * time.Millisecond})

	nodes := trigger + "," +
		node("x", "core.set@1", `{"fields":{"x":"{{ json.order * 10 }}"}}`, "") + "," +
		node("f", "core.filter@1", `{"condition":"{{ json.order > 1 }}"}`, "") + "," +
		node("s", "core.splitOut@1", `{"field":"lines"}`, "") + "," +
		node("use", "core.set@1", `{"fields":{"customer":"{{ nodes[\"t\"].json.customer }}","x":"{{ nodes.x.json.x }}","orders":"{{ len(nodes[\"t\"].items) }}"}}`, "") + "," +
		node("c", "core.code@1", `{"code":"return [{ json: { n: items.length } }];"}`, "") + "," +
		node("after", "core.set@1", `{"fields":{"first":"{{ nodes[\"t\"].json.customer }}"}}`, "") + "," +
		node("agg", "core.aggregate@1", `{"field":"{{ nodes[\"t\"].json.customer }}"}`, "")
	conns := conn("t", "main", "x", "main") + "," + conn("x", "main", "f", "main") + "," + conn("f", "main", "s", "main") + "," +
		conn("s", "main", "use", "main") + "," + conn("use", "main", "c", "main") + "," + conn("c", "main", "after", "main") + "," +
		conn("x", "main", "agg", "main")
	wfID, v := e.deploy(wf(nodes, conns))
	id := e.start(wfID, v, `[{"order":1,"customer":"ann","lines":[{"sku":"a"}]},{"order":2,"customer":"bob","lines":[{"sku":"b"},{"sku":"c"}]}]`)
	if ex := e.wait(id); ex.Status != "succeeded" {
		t.Fatalf("execution %s: %s", ex.Status, ex.Error)
	}
	got, _ := json.Marshal(e.output(id, "use", "main"))
	if want := `[{"customer":"bob","orders":2,"sku":"b","x":20},{"customer":"bob","orders":2,"sku":"c","x":20}]`; string(got) != want {
		t.Errorf("use: %s, want %s", got, want)
	}
	if got, _ := json.Marshal(e.output(id, "after", "main")); string(got) != `[{"first":"ann","n":2}]` {
		t.Errorf("fallback: %s", got)
	}
	if got := e.output(id, "agg", "main"); len(got) != 1 || got[0]["ann"] == nil {
		t.Errorf("node-level parameter: %v", got)
	}
}
