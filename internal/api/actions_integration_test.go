package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/store/storetest"
)

// TestAgentActions covers ADR 0045 step 1: the act capability with its
// lists, call_node as an agent execution in the hidden action workflow,
// traces, end_trace and abandoning.
func TestAgentActions(t *testing.T) {
	st, appURL := storetest.SetupURL(t)
	c, svc := newServerWith(t, st, registry.New().Register(core.All()...).Register(httpnode.New(http.DefaultClient)).
		RegisterCredentialTypes(httpnode.CredentialTypes()...))
	ctx := context.Background()
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"key": r.Header.Get("X-Api-Key"), "path": r.URL.Path})
	}))
	defer api.Close()

	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Ops"}), 201, "project"), "id")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "shop-api", "type": "httpHeader",
		"data": map[string]any{"name": "X-Api-Key", "value": "s3cret"}}), 201, "credential")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "other", "type": "httpHeader",
		"data": map[string]any{"name": "X-Api-Key", "value": "other"}}), 201, "credential")
	issue := func(body map[string]any, status int) resp {
		return c.want(c.do("POST", "/v1/projects/"+pid+"/agent-tokens", owner, body), status, "agent token")
	}

	// Issuing: the lists need act, and node types must be well formed.
	issue(map[string]any{"name": "x", "capabilities": []string{"invoke"}, "actTypes": []string{"http.request@1"}}, 400)
	issue(map[string]any{"name": "x", "capabilities": []string{"act"}, "actTypes": []string{"http request"}}, 400)
	created := issue(map[string]any{"name": "agent", "capabilities": []string{"act"},
		"actTypes": []string{"http.request@1", "core.set@1", "core.wait@1", "http.request@1"}, "actCredentials": []string{"shop-api"}}, 201)
	actTok := str(created, "token")
	if got := created.body["actTypes"]; len(got.([]any)) != 3 {
		t.Errorf("actTypes not deduplicated: %v", got)
	}
	bare := str(issue(map[string]any{"name": "bare", "capabilities": []string{"act"}}, 201), "token")
	invoke := str(issue(map[string]any{"name": "inv", "capabilities": []string{"invoke"}}, 201), "token")

	actions := "/v1/projects/" + pid + "/actions"
	get := map[string]any{"type": "http.request@1", "params": map[string]any{"url": api.URL + "/orders/7"},
		"credentials": map[string]any{"auth": "shop-api"}, "task": "check-order"}

	// Refusals: capability, lists, task, node kinds, credentials.
	c.want(c.do("POST", actions, invoke, get), 403, "invoke token")
	c.want(c.do("POST", actions, bare, get), 403, "empty act lists")
	other := clone(get)
	other["credentials"] = map[string]any{"auth": "other"}
	c.want(c.do("POST", actions, actTok, other), 403, "credential not listed")
	badTask := clone(get)
	badTask["task"] = "Check Order"
	c.want(c.do("POST", actions, actTok, badTask), 400, "task name")
	wait := map[string]any{"type": "core.wait@1", "params": map[string]any{"amount": 1, "unit": "seconds"}, "task": "x"}
	c.want(c.do("POST", actions, actTok, wait), 400, "wait refused")
	trig := map[string]any{"type": "core.manualTrigger@1", "task": "x"}
	c.want(c.do("POST", actions, owner, trig), 400, "trigger refused")
	badParams := clone(get)
	badParams["params"] = map[string]any{"url": 42}
	c.want(c.do("POST", actions, actTok, badParams), 422, "invalid params")

	// A first call starts a trace; the execution runs in mode agent with
	// the credential resolved by name.
	started := c.want(c.do("POST", actions, actTok, get), 202, "action")
	trace, exID := str(started, "traceId"), str(started, "executionId")
	ex := c.waitExecution(owner, exID).body
	if ex["status"] != "succeeded" || ex["mode"] != "agent" {
		t.Fatalf("action execution: %v", ex)
	}
	out := c.want(c.do("GET", "/v1/executions/"+exID+"/node-runs/action", actTok, nil), 200, "act token reads its output")
	body := out.body["outputs"].(map[string]any)["main"].([]any)[0].(map[string]any)["body"].(map[string]any)
	// The API saw the secret; the stored output has it redacted.
	if body["key"] != "[redacted]" || body["path"] != "/orders/7" {
		t.Errorf("action output %v", body)
	}

	// A later call continues the trace; another task or token may not.
	next := clone(get)
	next["traceId"] = trace
	next["input"] = map[string]any{"order": 7}
	ex2 := str(c.want(c.do("POST", actions, actTok, next), 202, "second call"), "executionId")
	c.waitExecution(owner, ex2)
	wrongTask := clone(next)
	wrongTask["task"] = "refund-order"
	c.want(c.do("POST", actions, actTok, wrongTask), 409, "other task")
	c.want(c.do("POST", actions, owner, next), 409, "other token")

	tv := c.want(c.do("GET", "/v1/traces/"+trace, actTok, nil), 200, "trace")
	if tv.body["status"] != "open" || tv.body["task"] != "check-order" || tv.body["calls"] != float64(2) ||
		!slices.Equal(anyStrings(tv.body["executions"]), []string{exID, ex2}) {
		t.Errorf("trace %v", tv.body)
	}

	// end_trace closes it once; later calls are refused.
	end := "/v1/projects/" + pid + "/traces/" + trace + "/end"
	c.want(c.do("POST", end, actTok, map[string]any{"outcome": "done"}), 400, "bad outcome")
	c.want(c.do("POST", end, invoke, map[string]any{"outcome": "succeeded"}), 403, "invoke token ends")
	ended := c.want(c.do("POST", end, actTok, map[string]any{"outcome": "succeeded", "note": "order 7 is fine"}), 200, "end")
	if ended.body["status"] != "succeeded" || ended.body["note"] != "order 7 is fine" {
		t.Errorf("ended %v", ended.body)
	}
	c.want(c.do("POST", end, actTok, map[string]any{"outcome": "failed"}), 409, "ended twice")
	c.want(c.do("POST", actions, actTok, next), 409, "call on ended trace")

	// The hidden workflow is not listed.
	for _, w := range itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/workflows", owner, nil), 200, "list")) {
		t.Errorf("hidden workflow listed: %v", w)
	}

	// A trace without a call for 24 hours is abandoned.
	open := str(c.want(c.do("POST", actions, actTok, get), 202, "new trace"), "traceId")
	// The container's superuser bypasses row-level security.
	conn, err := pgx.Connect(ctx, storetest.WithUser(t, appURL, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "UPDATE agent_traces SET last_call_at = now() - interval '25 hours' WHERE id = $1", open); err != nil {
		t.Fatal(err)
	}
	stale := clone(get)
	stale["traceId"] = open
	c.want(c.do("POST", actions, actTok, stale), 409, "stale trace")
	if n, err := st.AbandonTraces(ctx, 100); err != nil || n != 1 {
		t.Fatalf("abandon: %d %v", n, err)
	}
	if s := c.want(c.do("GET", "/v1/traces/"+open, owner, nil), 200, "trace").body["status"]; s != "abandoned" {
		t.Errorf("status %v", s)
	}

	// An act policy for http.request: such actions wait for a person, other
	// node types run; approving replays the action and starts its trace.
	pol := "/v1/projects/" + pid + "/approval-policies/"
	c.want(c.do("PUT", pol+"act", owner, map[string]any{"workflows": []string{pid}}), 400, "act policy with workflows")
	c.want(c.do("PUT", pol+"run", owner, map[string]any{"nodeTypes": []string{"http.request@1"}}), 400, "nodeTypes on a run policy")
	if got := c.want(c.do("PUT", pol+"act", owner, map[string]any{"nodeTypes": []string{"http.request@1", "http.request@1"}}), 200, "act policy").body; len(got["nodeTypes"].([]any)) != 1 {
		t.Errorf("policy %v", got)
	}
	set := map[string]any{"type": "core.set@1", "params": map[string]any{"fields": map[string]any{"ok": true}}, "task": "check-order"}
	c.want(c.do("POST", actions, actTok, set), 202, "uncovered node type runs")
	gated := c.want(c.do("POST", actions, actTok, get), 202, "gated action")
	ap, _ := gated.body["approval"].(map[string]any)
	if ap == nil || ap["action"] != "act" || gated.body["executionId"] != nil {
		t.Fatalf("not gated: %v", gated.body)
	}
	if sum, _ := ap["summary"].(map[string]any); sum["type"] != "http.request@1" || sum["task"] != "check-order" {
		t.Errorf("summary %v", ap["summary"])
	}
	c.want(c.do("POST", actions, owner, get), 202, "people are not gated")
	done := c.want(c.do("POST", "/v1/approvals/"+ap["id"].(string)+"/approve", owner, nil), 200, "approve").body
	result, _ := done["result"].(map[string]any)
	if done["status"] != "approved" || result["traceId"] == nil || result["executionId"] == nil {
		t.Fatalf("approved %v", done)
	}
	if ex := c.waitExecution(owner, result["executionId"].(string)).body; ex["status"] != "succeeded" || ex["mode"] != "agent" {
		t.Errorf("approved action %v", ex)
	}
	if tv := c.want(c.do("GET", "/v1/traces/"+result["traceId"].(string), actTok, nil), 200, "trace").body; tv["calls"] != float64(1) {
		t.Errorf("trace of the approved action %v", tv)
	}
	c.want(c.do("DELETE", pol+"act", owner, nil), 204, "drop policy")

	// MCP: act tokens get call_node, end_trace, get_trace and the node types.
	sess, err := mcpSession(t, c, actTok)
	if err != nil {
		t.Fatal(err)
	}
	names := toolNames(t, sess)
	for _, n := range []string{"call_node", "end_trace", "get_trace", "describe_node_types", "get_authoring_guide", "list_approval_policies", "get_execution"} {
		if !slices.Contains(names, n) {
			t.Errorf("act tools %v lack %s", names, n)
		}
	}
	if slices.Contains(names, "deploy") || slices.Contains(names, "run_workflow") {
		t.Errorf("act tools %v", names)
	}
	text, isErr := call(t, sess, "call_node", map[string]any{"type": "http.request@1", "params": map[string]any{"url": api.URL + "/x"},
		"credentials": map[string]any{"auth": "shop-api"}, "task": "check-order"})
	var res struct {
		TraceID string                                 `json:"traceId"`
		Status  string                                 `json:"status"`
		Outputs map[string]map[string][]map[string]any `json:"outputs"`
	}
	if isErr || json.Unmarshal([]byte(text), &res) != nil || res.Status != "succeeded" || res.TraceID == "" ||
		res.Outputs["action"]["main"][0]["body"].(map[string]any)["path"] != "/x" {
		t.Fatalf("call_node: %v %s", isErr, text)
	}
	if text, isErr := call(t, sess, "end_trace", map[string]any{"traceId": res.TraceID, "outcome": "failed"}); isErr || !strings.Contains(text, `"failed"`) {
		t.Errorf("end_trace: %s", text)
	}
	if text, isErr := call(t, sess, "call_node", map[string]any{"type": "core.wait@1", "task": "x"}); !isErr || !strings.Contains(text, "cannot run as an action") {
		t.Errorf("call_node wait: %s", text)
	}
}

func clone(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func anyStrings(v any) []string {
	xs, _ := v.([]any)
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i], _ = x.(string)
	}
	return out
}
