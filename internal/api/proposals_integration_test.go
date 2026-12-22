package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cocon.xebi.io/internal/api"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

// fakeShop answers GET /orders/{id} and POST /orders/{id}/refund and keeps
// the refunds it was asked for.
type fakeShop struct {
	*httptest.Server
	mu      sync.Mutex
	refunds []string
	down    atomic.Bool // orders answer 503
}

func newFakeShop(t *testing.T) *fakeShop {
	s := &fakeShop{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		if s.down.Load() {
			http.Error(w, "maintenance", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id": %s, "total": %s.5}`, r.PathValue("id"), r.PathValue("id"))
	})
	mux.HandleFunc("POST /orders/{id}/refund", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		s.refunds = append(s.refunds, fmt.Sprintf("%s %v %v", r.PathValue("id"), in["amount"], in["currency"]))
		_, _ = fmt.Fprintf(w, `{"refund": "R-%s"}`, r.PathValue("id"))
	})
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func (s *fakeShop) last() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.refunds) == 0 {
		return ""
	}
	return s.refunds[len(s.refunds)-1]
}

// refundTrace does the refund-order task once with call_node.
func refundTrace(t *testing.T, c client, tok, pid, shop string, order int, outcome string) string {
	t.Helper()
	act := func(body map[string]any) (string, string) {
		body["task"], body["credentials"] = "refund-order", map[string]any{"auth": "shop-api"}
		body["type"] = "http.request@1"
		r := c.want(c.do("POST", "/v1/projects/"+pid+"/actions", tok, body), 202, "action")
		if s := c.waitExecution(tok, str(r, "executionId")).body["status"]; s != "succeeded" {
			t.Fatalf("action %v", s)
		}
		return str(r, "traceId"), str(r, "executionId")
	}
	trace, _ := act(map[string]any{"params": map[string]any{"url": fmt.Sprintf("%s/orders/%d", shop, order)}})
	act(map[string]any{"traceId": trace, "params": map[string]any{"method": "POST", "url": fmt.Sprintf("%s/orders/%d/refund", shop, order),
		"bodyType": "json", "body": map[string]any{"amount": float64(order) + 0.5, "currency": "EUR"}}})
	c.want(c.do("POST", "/v1/projects/"+pid+"/traces/"+trace+"/end", tok, map[string]any{"outcome": outcome}), 200, "end")
	return trace
}

// refundEnv is a project with the shop's credential.
type refundEnv struct {
	c          client
	st         *store.Store
	engine     *runner.Engine
	owner, pid string
	shop       *fakeShop
}

func newRefundEnv(t *testing.T) refundEnv {
	t.Helper()
	st := storetest.Setup(t)
	var engine *runner.Engine
	c, svc := newServerWith(t, st, registry.New().Register(core.All()...).Register(httpnode.New(http.DefaultClient), testrun.Pinned{}).
		RegisterCredentialTypes(httpnode.CredentialTypes()...), func(d *api.Deps) { engine = d.Engine })
	_, _, owner, err := svc.Bootstrap(context.Background(), "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Ops"}), 201, "project"), "id")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "shop-api", "type": "httpBearer",
		"data": map[string]any{"token": "s3cret"}}), 201, "credential")
	return refundEnv{c: c, st: st, engine: engine, owner: owner, pid: pid, shop: newFakeShop(t)}
}

// token issues an agent token with these capabilities.
func (e refundEnv) token(caps ...string) string {
	body := map[string]any{"name": strings.Join(caps, "+"), "capabilities": caps}
	if slices.Contains(caps, "act") {
		body["actTypes"], body["actCredentials"] = []string{"http.request@1"}, []string{"shop-api"}
	}
	return str(e.c.want(e.c.do("POST", "/v1/projects/"+e.pid+"/agent-tokens", e.owner, body), 201, "agent token"), "token")
}

type proposal struct {
	Key        string           `json:"key"`
	Definition map[string]any   `json:"definition"`
	Fixtures   []map[string]any `json:"fixtures"`
	Issues     []any            `json:"issues"`
	Report     struct {
		Used, Unexplained, NotCovered []any
		Inputs                        []string
	} `json:"report"`
}

// TestProposeWorkflow (ADR 0045 step 2): three traces of a task become a
// draft whose fixtures pass and which, once published, does the task.
func TestProposeWorkflow(t *testing.T) {
	e := newRefundEnv(t)
	c, owner, pid, shop, issue := e.c, e.owner, e.pid, e.shop, e.token
	actTok, author := issue("act"), issue("author")
	path := "/v1/projects/" + pid + "/proposals"

	refundTrace(t, c, actTok, pid, shop.URL, 41, "succeeded")
	refundTrace(t, c, actTok, pid, shop.URL, 42, "succeeded")
	failed := refundTrace(t, c, actTok, pid, shop.URL, 43, "failed")

	// Too few succeeded traces: a report, no draft.
	r := c.want(c.do("POST", path, author, map[string]any{"task": "refund-order"}), 200, "two traces")
	if r.body["definition"] != nil || len(r.body["fixtures"].([]any)) != 0 {
		t.Errorf("proposal from two traces: %v", r.body)
	}
	last := refundTrace(t, c, actTok, pid, shop.URL, 44, "succeeded")

	c.want(c.do("POST", path, actTok, map[string]any{"task": "refund-order"}), 403, "act token")
	c.want(c.do("POST", path, issue("diagnose"), map[string]any{"task": "refund-order"}), 403, "diagnose token")
	c.want(c.do("POST", path, author, map[string]any{"task": "Refund"}), 400, "task name")
	c.want(c.do("POST", path, author, map[string]any{"task": "refund-order", "traces": []string{failed}}), 400, "failed trace")
	c.want(c.do("POST", path, author, map[string]any{"task": "other", "traces": []string{last}}), 400, "trace of another task")

	sess, err := mcpSession(t, c, author)
	if err != nil {
		t.Fatal(err)
	}
	text, isErr := call(t, sess, "propose_workflow", map[string]any{"task": "refund-order"})
	var prop proposal
	if isErr || json.Unmarshal([]byte(text), &prop) != nil {
		t.Fatalf("propose_workflow: %v %s", isErr, text)
	}
	if prop.Key != "refund-order" || len(prop.Fixtures) != 3 || len(prop.Report.Used) != 3 || len(prop.Report.Unexplained) != 0 ||
		len(prop.Issues) != 0 || !slices.Equal(prop.Report.Inputs, []string{"orderId"}) {
		t.Fatalf("proposal %s", text)
	}
	if strings.Contains(text, "s3cret") || !strings.Contains(text, `"name": "shop-api"`) {
		t.Errorf("credentials in %s", text)
	}
	if ws := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/workflows", owner, nil), 200, "list")); len(ws) != 0 {
		t.Errorf("the proposal saved something: %v", ws)
	}

	// The normal path: tests, deploy, publish (here by the owner), run.
	wf := []any{map[string]any{"key": prop.Key, "definition": prop.Definition}}
	if text, isErr := call(t, sess, "run_tests", map[string]any{"workflows": wf, "fixtures": prop.Fixtures}); isErr || !strings.Contains(text, `"passed": true`) || strings.Contains(text, `"passed": false`) {
		t.Fatalf("fixtures: %s", text)
	}
	if text, isErr := call(t, sess, "deploy", map[string]any{"workflows": wf}); isErr {
		t.Fatalf("deploy: %s", text)
	}
	d := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{"workflows": wf, "publish": true}), 200, "publish"))
	wid := d[prop.Key]["workflowId"].(string)
	ex := c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", owner, map[string]any{"input": map[string]any{"orderId": "77"}}), 202, "run")
	if got := c.waitExecution(owner, str(ex, "executionId")).body; got["status"] != "succeeded" {
		t.Fatalf("run %v", got)
	}
	if got := shop.last(); got != "77 77.5 EUR" {
		t.Errorf("the workflow refunded %q", got)
	}

	// The key is taken now; the next proposal says so.
	r = c.want(c.do("POST", path, author, map[string]any{"task": "refund-order"}), 200, "again")
	if r.body["key"] != "refund-order-2" || !strings.Contains(fmt.Sprint(r.body["report"]), "already has a workflow") {
		t.Errorf("second proposal %v %v", r.body["key"], r.body["report"])
	}
}

// TestPublishEvidence (ADR 0045 step 3): the publish approval of a proposed
// workflow shows its traces and fixture results, publishing links the task,
// and call_node then points to run_<key>.
func TestPublishEvidence(t *testing.T) {
	e := newRefundEnv(t)
	c := e.c
	agent := e.token("act", "author", "invoke")
	actOnly := e.token("act")
	for _, n := range []int{41, 42, 44} {
		refundTrace(t, c, agent, e.pid, e.shop.URL, n, "succeeded")
	}
	c.want(c.do("PUT", "/v1/projects/"+e.pid+"/approval-policies/publish", e.owner, map[string]any{}), 200, "policy")
	sess, err := mcpSession(t, c, agent)
	if err != nil {
		t.Fatal(err)
	}
	var prop proposal
	text, _ := call(t, sess, "propose_workflow", map[string]any{"task": "refund-order"})
	if err := json.Unmarshal([]byte(text), &prop); err != nil {
		t.Fatal(err)
	}
	from := prop.Definition["crystallizedFrom"].(map[string]any)
	if from["task"] != "refund-order" || len(from["traces"].([]any)) != 3 {
		t.Fatalf("crystallizedFrom %v", from)
	}
	unknown := "01900000-0000-7000-8000-000000000000"
	from["traces"] = append(from["traces"].([]any), unknown) // e.g. from another server

	deployed := func(def map[string]any) string {
		text, isErr := call(t, sess, "deploy", map[string]any{"workflows": []any{map[string]any{"key": prop.Key, "definition": def}}})
		var plan struct {
			Workflows []struct{ WorkflowID string } `json:"workflows"`
		}
		if isErr || json.Unmarshal([]byte(text), &plan) != nil {
			t.Fatalf("deploy: %s", text)
		}
		return plan.Workflows[0].WorkflowID
	}
	wid := deployed(prop.Definition)

	// One fixture as recorded, one edited, one that fails, one that would
	// reach the shop.
	edited, broken, live := prop.Fixtures[1], clone(prop.Fixtures[2]), clone(prop.Fixtures[0])
	pins := edited["fixture"].(map[string]any)["pin"].(map[string]any)
	pins["step1"].(map[string]any)["main"].([]any)[0].(map[string]any)["body"].(map[string]any)["id"] = 0
	delete(broken, "trace")
	broken["name"] = "broken"
	broken["fixture"] = clone(broken["fixture"].(map[string]any))
	broken["fixture"].(map[string]any)["expect"] = map[string]any{"nodes": map[string]any{"step2": map[string]any{"main": map[string]any{"count": 7}}}}
	live["name"], live["fixture"] = "live", map[string]any{"live": []string{"step1", "step2"}, "input": map[string]any{"orderId": "1"}, "expect": map[string]any{}}
	refunds := e.shop.last()
	text, isErr := call(t, sess, "request_publish", map[string]any{"workflowId": wid, "fixtures": []any{prop.Fixtures[0], edited, broken, live}})
	var req struct {
		Approval struct {
			ID      string `json:"id"`
			Summary struct {
				Evidence struct {
					Task     string           `json:"task"`
					Traces   []map[string]any `json:"traces"`
					Fixtures []map[string]any `json:"fixtures"`
				} `json:"evidence"`
			} `json:"summary"`
		} `json:"approval"`
	}
	if isErr || json.Unmarshal([]byte(text), &req) != nil {
		t.Fatalf("request_publish: %s", text)
	}
	ev := req.Approval.Summary.Evidence
	var got []string
	for _, tr := range ev.Traces {
		got = append(got, fmt.Sprint(tr["status"]))
	}
	for _, f := range ev.Fixtures {
		got = append(got, fmt.Sprintf("%v recorded=%v failed=%v error=%v", f["passed"], f["recorded"], f["failed"], f["error"] != nil))
	}
	want := []string{"succeeded", "succeeded", "succeeded", "not_found",
		"true recorded=true failed=<nil> error=false", "true recorded=false failed=<nil> error=false",
		"false recorded=false failed=[step2.main] error=false", "false recorded=false failed=<nil> error=true"}
	if ev.Task != "refund-order" || !slices.Equal(got, want) {
		t.Errorf("evidence\n got %q\nwant %q", got, want)
	}
	if e.shop.last() != refunds {
		t.Error("a fixture reached the shop")
	}
	// The approval stores results, not the fixtures' data.
	if stored := fmt.Sprint(c.want(c.do("GET", "/v1/approvals/"+req.Approval.ID, e.owner, nil), 200, "approval").body); strings.Contains(stored, "R-41") || strings.Contains(stored, "fixture:map") {
		t.Errorf("approval holds data: %s", stored)
	}

	hint := func(tok string) string {
		s, err := mcpSession(t, c, tok)
		if err != nil {
			t.Fatal(err)
		}
		text, isErr := call(t, s, "call_node", map[string]any{"type": "http.request@1", "params": map[string]any{"url": e.shop.URL + "/orders/1"},
			"credentials": map[string]any{"auth": "shop-api"}, "task": "refund-order"})
		var res struct{ Hint string }
		if isErr || json.Unmarshal([]byte(text), &res) != nil {
			t.Fatalf("call_node: %s", text)
		}
		return res.Hint
	}
	if h := hint(agent); h != "" {
		t.Errorf("hint before publishing: %s", h)
	}
	if a := c.want(c.do("POST", "/v1/approvals/"+req.Approval.ID+"/approve", e.owner, nil), 200, "approve").body; a["status"] != "approved" {
		t.Fatalf("approval %v", a)
	}
	if w := c.want(c.do("GET", "/v1/workflows/"+wid, e.owner, nil), 200, "workflow").body; w["task"] != "refund-order" {
		t.Errorf("task %v", w["task"])
	}
	if h := hint(agent); !strings.Contains(h, "run_refund-order") {
		t.Errorf("hint %q", h)
	}
	if h := hint(actOnly); strings.Contains(h, "run_refund-order") || !strings.Contains(h, "may not run it") {
		t.Errorf("hint for an act token %q", h)
	}

	// People run tests themselves; the evidence is for agents' requests.
	c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", e.owner, map[string]any{"fixtures": prop.Fixtures}), 400, "owner with fixtures")

	// A task has one workflow: the latest publish takes it, also when the
	// definition itself is the same, and publishing without it lets go.
	publish := func(key string, def map[string]any) string {
		d := entries(c.want(c.do("POST", "/v1/projects/"+e.pid+"/deploy", e.owner, map[string]any{
			"workflows": []any{map[string]any{"key": key, "definition": def}}, "publish": true}), 200, "publish "+key))
		return d[key]["workflowId"].(string)
	}
	taskOf := func(id string) any {
		return c.want(c.do("GET", "/v1/workflows/"+id, e.owner, nil), 200, "workflow").body["task"]
	}
	second := publish("refund-2", prop.Definition)
	if taskOf(second) != "refund-order" || taskOf(wid) != nil {
		t.Errorf("tasks %v %v", taskOf(second), taskOf(wid))
	}
	plain := clone(prop.Definition)
	delete(plain, "crystallizedFrom")
	publish("refund-2", plain)
	if taskOf(second) != nil {
		t.Errorf("task kept: %v", taskOf(second))
	}
	bad := clone(prop.Definition)
	bad["crystallizedFrom"] = map[string]any{"task": "Refund Order"}
	c.want(c.do("POST", "/v1/projects/"+e.pid+"/deploy", e.owner, map[string]any{"workflows": []any{map[string]any{"key": "x", "definition": bad}}}), 422, "bad task")
}

// TestRegressionFlags (ADR 0045 step 4): failed runs of a crystallized
// workflow flag it, agents are told to fall back, the project's
// notification workflow starts, and a new version, a rollback or a person
// clears the flag.
func TestRegressionFlags(t *testing.T) {
	e := newRefundEnv(t)
	c := e.c
	agent, invoker := e.token("act", "author", "invoke"), e.token("invoke")
	for _, n := range []int{41, 42, 44} {
		refundTrace(t, c, agent, e.pid, e.shop.URL, n, "succeeded")
	}
	var prop proposal
	r := c.want(c.do("POST", "/v1/projects/"+e.pid+"/proposals", agent, map[string]any{"task": "refund-order"}), 200, "propose")
	if b, _ := json.Marshal(r.body); json.Unmarshal(b, &prop) != nil {
		t.Fatalf("proposal %v", r.body)
	}
	deploy := func(key string, def map[string]any) string {
		d := entries(c.want(c.do("POST", "/v1/projects/"+e.pid+"/deploy", e.owner, map[string]any{
			"workflows": []any{map[string]any{"key": key, "definition": def}}, "publish": true}), 200, "publish "+key))
		return d[key]["workflowId"].(string)
	}
	version := func(after int, timeout string) map[string]any {
		def := clone(prop.Definition)
		def["settings"] = map[string]any{"timeout": timeout}
		if after > 0 {
			def["settings"].(map[string]any)["regressedAfter"] = after
		}
		return def
	}
	wid := deploy(prop.Key, version(0, "10m"))
	notify := deploy("ops/notify", map[string]any{"schemaVersion": 2, "name": "Notify", "connections": []any{},
		"nodes": []any{map[string]any{"id": "t", "name": "Start", "type": "core.manualTrigger@1", "settings": map[string]any{}}}})

	// The project setting: people who manage the project, own workflows only.
	setting := "/v1/projects/" + e.pid
	c.want(c.do("PATCH", setting, agent, map[string]any{"notifyWorkflowId": notify}), 403, "agent sets the notification workflow")
	c.want(c.do("PATCH", setting, e.owner, map[string]any{}), 400, "nothing to set")
	c.want(c.do("PATCH", setting, e.owner, map[string]any{"notifyWorkflowId": "01900000-0000-7000-8000-000000000000"}), 400, "unknown workflow")
	if pr := c.want(c.do("PATCH", setting, e.owner, map[string]any{"notifyWorkflowId": notify}), 200, "set").body; pr["notifyWorkflowId"] != notify || pr["role"] != "admin" {
		t.Errorf("project %v", pr)
	}

	run := func(order string) string {
		t.Helper()
		ex := str(c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", e.owner, map[string]any{"input": map[string]any{"orderId": order}}), 202, "run"), "executionId")
		return fmt.Sprint(c.waitExecution(e.owner, ex).body["status"])
	}
	flag := func() map[string]any {
		t.Helper()
		f, _ := c.want(c.do("GET", "/v1/workflows/"+wid, e.owner, nil), 200, "workflow").body["regression"].(map[string]any)
		return f
	}
	tool := func(tok, name string, args map[string]any) (hint, status, description string) {
		t.Helper()
		sess, err := mcpSession(t, c, tok)
		if err != nil {
			t.Fatal(err)
		}
		list, err := sess.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tl := range list.Tools {
			if tl.Name == name {
				description = tl.Description
			}
		}
		text, isErr := call(t, sess, name, args)
		var res struct{ Hint, Status string }
		if isErr || json.Unmarshal([]byte(text), &res) != nil {
			t.Fatalf("%s: %s", name, text)
		}
		return res.Hint, res.Status, description
	}
	const runTool = "run_refund-order"
	input := map[string]any{"input": map[string]any{"orderId": "7"}}

	if h, s, d := tool(agent, runTool, input); h != "" || s != "succeeded" || strings.Contains(d, "REGRESSED") {
		t.Errorf("healthy: %q %s %q", h, s, d)
	}

	// The first failure flags it, and the answer of that run says so.
	e.shop.down.Store(true)
	h, s, _ := tool(agent, runTool, input)
	if s != "failed" || !strings.Contains(h, "call_node") || !strings.Contains(h, "refund-order") {
		t.Errorf("failing run: %s %q", s, h)
	}
	f := flag()
	if f == nil || f["failures"] != 1.0 {
		t.Fatalf("flag %v", f)
	}
	if run("8") != "failed" || flag()["executionId"] != f["executionId"] {
		t.Error("a later failure changed the flag")
	}
	var event map[string]any
	events := 0
	for _, ev := range itemsOf(c.want(c.do("GET", "/v1/projects/"+e.pid+"/audit?via=engine", e.owner, nil), 200, "audit")) {
		event = ev
		events++
	}
	if events != 1 || event["action"] != "workflow.regressed" || event["tokenKind"] != "system" ||
		event["targets"].(map[string]any)["executionId"] != f["executionId"] || event["finishedAt"] == nil {
		t.Errorf("%d audit events, %v", events, event)
	}

	// The notification workflow starts once, with the failure.
	sched := runner.NewScheduler(e.engine, time.Second, slog.New(slog.DiscardHandler))
	sched.Tick(context.Background())
	sched.Tick(context.Background())
	runs := itemsOf(c.want(c.do("GET", "/v1/workflows/"+notify+"/executions", e.owner, nil), 200, "notifications"))
	if len(runs) != 1 || runs[0]["mode"] != "regression" {
		t.Fatalf("notifications %v", runs)
	}
	nid := runs[0]["id"].(string)
	c.waitExecution(e.owner, nid)
	news := fmt.Sprint(c.want(c.do("GET", "/v1/executions/"+nid+"/node-runs/t", e.owner, nil), 200, "input").body["outputs"])
	for _, want := range []string{"task:refund-order", "failures:1", fmt.Sprint(f["executionId"]), "key:refund-order", "lastNodeExecuted:step1"} {
		if !strings.Contains(news, want) {
			t.Errorf("notification without %s: %s", want, news)
		}
	}

	// While flagged: a succeeded run does not clear it, tools point to
	// call_node, and call_node no longer points to the workflow.
	e.shop.down.Store(false)
	h, s, d := tool(agent, runTool, input)
	if s != "succeeded" || !strings.Contains(h, "REGRESSED") || !strings.HasPrefix(d, "REGRESSED") {
		t.Errorf("flagged: %s %q %q", s, h, d)
	}
	if h, _, _ := tool(invoker, "run_workflow", map[string]any{"key": "refund-order", "input": input["input"]}); !strings.Contains(h, "REGRESSED") || strings.Contains(h, "call_node") {
		t.Errorf("flagged, token without act: %q", h)
	}
	if h, _, _ := tool(agent, "call_node", map[string]any{"type": "http.request@1", "params": map[string]any{"url": e.shop.URL + "/orders/1"},
		"credentials": map[string]any{"auth": "shop-api"}, "task": "refund-order"}); strings.Contains(h, runTool) || !strings.Contains(h, "regressed") {
		t.Errorf("call_node while flagged: %q", h)
	}

	// People clear it; agents cannot.
	clearPath := "/v1/workflows/" + wid + "/regression"
	c.want(c.do("DELETE", clearPath, agent, nil), 403, "agent clears")
	if flag() == nil {
		t.Fatal("the agent cleared the flag")
	}
	c.want(c.do("DELETE", clearPath, e.owner, nil), 204, "clear")
	c.want(c.do("DELETE", clearPath, e.owner, nil), 204, "clear again")
	if f := flag(); f != nil {
		t.Errorf("flag after clearing %v", f)
	}

	// Publishing another version clears it; publishing the same one does not.
	e.shop.down.Store(true)
	run("9")
	deploy(prop.Key, version(0, "10m"))
	if flag() == nil {
		t.Error("the same version cleared the flag")
	}
	deploy(prop.Key, version(2, "10m"))
	if flag() != nil {
		t.Error("a new version is flagged")
	}

	// Two in a row: a success in between starts over. Test runs, cancelled
	// runs and runs of other versions do not count.
	run("1")
	e.shop.down.Store(false)
	run("2")
	e.shop.down.Store(true)
	run("3")
	if f := flag(); f != nil {
		t.Errorf("flagged before two failures in a row: %v", f)
	}
	c.want(c.do("POST", "/v1/projects/"+e.pid+"/tests", e.owner, map[string]any{
		"workflows": []any{map[string]any{"key": prop.Key, "definition": version(2, "10m")}},
		"fixtures": []any{map[string]any{"key": prop.Key, "name": "live", "fixture": map[string]any{"live": []string{"step1", "step2"},
			"input": map[string]any{"orderId": "1"}, "expect": map[string]any{"status": "failed"}}}}}), 200, "tests")
	if f := flag(); f != nil {
		t.Errorf("a test run counted: %v", f)
	}
	run("4")
	if f := flag(); f == nil || f["failures"] != 2.0 {
		t.Errorf("flag after two failures in a row: %v", f)
	}

	// A rollback to another version clears it, too.
	vs := itemsOf(c.want(c.do("GET", "/v1/workflows/"+wid+"/versions", e.owner, nil), 200, "versions"))
	c.want(c.do("POST", "/v1/workflows/"+wid+"/rollback", e.owner, map[string]any{"versionId": vs[len(vs)-1]["id"]}), 200, "rollback")
	if f := flag(); f != nil {
		t.Errorf("flag after a rollback: %v", f)
	}

	// Workflows that do no agent task are never flagged.
	plain := version(0, "10m")
	delete(plain, "crystallizedFrom")
	deploy(prop.Key, plain)
	if run("5") != "failed" || flag() != nil {
		t.Error("a workflow without a task was flagged")
	}
	c.want(c.do("PATCH", setting, e.owner, map[string]any{"notifyWorkflowId": nil}), 200, "unset")
	bad := version(21, "10m")
	c.want(c.do("POST", "/v1/projects/"+e.pid+"/deploy", e.owner, map[string]any{"workflows": []any{map[string]any{"key": "x", "definition": bad}}}), 422, "threshold")
}
