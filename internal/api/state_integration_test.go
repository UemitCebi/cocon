package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

const syncWF = `{"schemaVersion":2,"name":"Sync","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"mark","name":"Watermark","type":"core.setState@1","params":{"max":{"since":"{{ json.updated }}"}},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"mark","toPort":"main"}]}`

// TestWorkflowStateAPI (ADR 0032): fixtures seed and assert state without
// saving it; real runs save it; people read and reset it; agents may read
// but not reset it.
func TestWorkflowStateAPI(t *testing.T) {
	st := storetest.Setup(t)
	c, svc := newServerWith(t, st, registry.New().Register(core.All()...).Register(httpnode.New(http.DefaultClient), testrun.Pinned{}).
		RegisterCredentialTypes(httpnode.CredentialTypes()...))
	ctx := context.Background()
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Data"}), 201, "project"), "id")
	wfs := bundle(t, "data/sync", syncWF)

	// Fixtures: the seeded state is the snapshot; expect.state checks what
	// the run would save.
	input := []any{map[string]any{"updated": "2026-02-01T00:00:00Z"}, map[string]any{"updated": "2026-01-15T00:00:00Z"}}
	fixtures := []map[string]any{
		{"key": "data/sync", "name": "advances", "fixture": map[string]any{"input": input,
			"state": map[string]any{"since": "2026-01-01T00:00:00Z"}, "expect": map[string]any{"state": map[string]any{"since": "2026-02-01T00:00:00Z"}}}},
		{"key": "data/sync", "name": "never-back", "fixture": map[string]any{"input": input,
			"state": map[string]any{"since": "2027-01-01T00:00:00Z", "other": 1}, "expect": map[string]any{"state": map[string]any{"since": "2027-01-01T00:00:00Z", "other": 1}}}},
		{"key": "data/sync", "name": "wrong", "fixture": map[string]any{"input": input,
			"expect": map[string]any{"state": map[string]any{"since": "2026-01-15T00:00:00Z"}}}},
		{"key": "data/sync", "name": "bad-state", "fixture": map[string]any{"state": map[string]any{"a-b": 1}, "expect": map[string]any{}}},
	}
	r := c.want(c.do("POST", "/v1/projects/"+pid+"/tests", owner, map[string]any{"workflows": wfs, "fixtures": fixtures}), 200, "tests")
	results := map[string]map[string]any{}
	for _, x := range r.body["results"].([]any) {
		res := x.(map[string]any)
		results[res["name"].(string)] = res
	}
	for _, name := range []string{"advances", "never-back"} {
		if results[name]["passed"] != true {
			t.Errorf("%s: %v", name, results[name])
		}
	}
	if res := results["wrong"]; res["passed"] != false || !strings.Contains(jsonStr(t, res["failures"]), "state is") {
		t.Errorf("wrong: %v", res)
	}
	if res := results["bad-state"]; res["passed"] == true || !strings.Contains(jsonStr(t, res), "state key") {
		t.Errorf("bad-state: %v", res)
	}

	deployed := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{"workflows": wfs}), 200, "deploy"))
	wf := deployed["data/sync"]["workflowId"].(string)
	statePath := "/v1/workflows/" + wf + "/state"
	if got := c.want(c.do("GET", statePath, owner, nil), 200, "state"); got.body["version"] != float64(0) || jsonStr(t, got.body["state"]) != "{}" {
		t.Fatalf("tests saved state: %v", got.body)
	}

	// A real run saves it and records it on the execution.
	run := c.want(c.do("POST", "/v1/workflows/"+wf+"/executions", owner, map[string]any{"version": "draft", "input": input}), 202, "run")
	execID := str(run, "executionId")
	deadline := time.Now().Add(20 * time.Second)
	var ex resp
	for ex = c.want(c.do("GET", "/v1/executions/"+execID, owner, nil), 200, "poll"); str(ex, "status") != "succeeded"; ex = c.want(c.do("GET", "/v1/executions/"+execID, owner, nil), 200, "poll") {
		if time.Now().After(deadline) || str(ex, "status") == "failed" {
			t.Fatalf("run: %v", ex.body)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(jsonStr(t, ex.body["stateAfter"]), "2026-02-01T00:00:00Z") {
		t.Errorf("stateAfter: %v", ex.body["stateAfter"])
	}
	got := c.want(c.do("GET", statePath, owner, nil), 200, "state")
	if got.body["version"] != float64(1) || got.body["executionId"] != execID || !strings.Contains(jsonStr(t, got.body["state"]), "2026-02-01") {
		t.Errorf("after run: %v", got.body)
	}

	// People reset it; invalid states are refused.
	put := c.want(c.do("PUT", statePath, owner, map[string]any{"state": map[string]any{"since": "2025-01-01T00:00:00Z"}}), 200, "reset")
	if put.body["version"] != float64(2) || put.body["updatedBy"] == nil {
		t.Errorf("reset: %v", put.body)
	}
	c.want(c.do("PUT", statePath, owner, map[string]any{"state": map[string]any{"a-b": 1}}), 400, "invalid key")
	c.want(c.do("PUT", statePath, owner, map[string]any{"state": []any{1}}), 400, "not an object")

	// Agents read it but cannot reset it.
	bot := str(c.want(c.do("POST", "/v1/projects/"+pid+"/agent-tokens", owner, map[string]any{"name": "bot", "capabilities": []string{"invoke", "diagnose", "author"}}), 201, "token"), "token")
	c.want(c.do("GET", statePath, bot, nil), 200, "agent reads")
	c.want(c.do("PUT", statePath, bot, map[string]any{"state": map[string]any{}}), 403, "agent resets")
}
