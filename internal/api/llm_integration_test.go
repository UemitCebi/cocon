package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/llm"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

// triageWF classifies support tickets with the LLM node (structured answer)
// and keeps only the billing ones.
const triageWF = `{"schemaVersion":2,"name":"ticket triage","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"classify","name":"Classify","type":"llm.prompt@1","credentials":{"llm":{"name":"claude"}},
  "params":{"model":"claude-haiku-5-5","effort":"low","system":"Classify the support ticket.","prompt":"{{ json.text }}",
   "schema":{"type":"object","required":["label"],"properties":{"label":{"enum":["billing","bug","other"]}}},"outputField":"triage"},
  "settings":{"retry":{"maxAttempts":2,"backoff":"fixed","initialDelay":"10ms"}}},
 {"id":"billing","name":"Billing?","type":"core.filter@1","params":{"condition":"{{ json.triage.label == 'billing' }}"},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"classify","toPort":"main"},
  {"from":"classify","fromPort":"main","to":"billing","toPort":"main"}]}`

// TestLLMNode is the 4d reference for the LLM node (ADR 0035): a person
// creates the provider credential, fixtures must pin the node, a published
// workflow classifies tickets through a fake Anthropic API, the token usage
// lands in the node run's metrics, and an answer that misses the schema is
// retried.
func TestLLMNode(t *testing.T) {
	st, _ := storetest.SetupURL(t)
	ctx := context.Background()

	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "sk-ant-test" {
			http.Error(w, `{"type":"error","error":{"type":"authentication_error","message":"bad key"}}`, http.StatusUnauthorized)
			return
		}
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		label := "bug"
		switch text := req.Messages[0].Content; {
		case strings.Contains(text, "invoice"):
			label = "billing"
		case strings.Contains(text, "flaky") && calls.Load() == 0:
			label = "unsure" // misses the schema once; the retry gets a valid answer
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": `{"label":"` + label + `"}`}},
			"stop_reason": "end_turn", "usage": map[string]any{"input_tokens": 100, "output_tokens": 10}})
	}))
	defer api.Close()

	loopback := netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}
	reg := registry.New().Register(core.All()...).Register(testrun.Pinned{}, llm.New(netguard.NewClient(loopback, netguard.Options{}))).
		RegisterCredentialTypes(llm.CredentialType())
	c, svc := newServerWith(t, st, reg)
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Support"}), 201, "project"), "id")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "claude", "type": "llmProvider",
		"data": map[string]any{"provider": "anthropic", "apiKey": "sk-ant-test", "baseUrl": api.URL, "models": "claude-haiku-5-5"}}), 201, "credential")

	// Fixtures: an unpinned LLM node is refused (it costs money and varies); pinned, it passes.
	wfs := bundle(t, "support/triage", triageWF)
	pinned := map[string]any{"classify": map[string]any{"main": []any{map[string]any{"text": "invoice", "triage": map[string]any{"label": "billing"}}}}}
	rep := c.want(c.do("POST", "/v1/projects/"+pid+"/tests", owner, map[string]any{"workflows": wfs, "fixtures": []any{
		map[string]any{"key": "support/triage", "name": "unpinned", "fixture": map[string]any{"expect": map[string]any{}}},
		map[string]any{"key": "support/triage", "name": "pinned", "fixture": map[string]any{"pin": pinned,
			"expect": map[string]any{"nodes": map[string]any{"billing": map[string]any{"main": map[string]any{"match": "subset",
				"items": []any{map[string]any{"triage": map[string]any{"label": "billing"}}}}}}}}},
	}}), 200, "tests")
	for _, x := range rep.body["results"].([]any) {
		res := x.(map[string]any)
		switch res["name"] {
		case "unpinned":
			if res["passed"] != false || !strings.Contains(fmtJSON(res), "must be pinned or listed in live: classify") {
				t.Errorf("unpinned: %s", fmtJSON(res))
			}
		case "pinned":
			if res["passed"] != true {
				t.Errorf("pinned: %s", fmtJSON(res))
			}
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("tests called the LLM %d times", calls.Load())
	}

	wid := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{"workflows": wfs, "publish": true}), 200, "deploy"))["support/triage"]["workflowId"].(string)
	start := c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", owner, map[string]any{"input": []any{
		map[string]any{"text": "My invoice is wrong"}, map[string]any{"text": "The app crashes"}}}), 202, "run")
	eid := str(start, "executionId")
	if ex := c.waitExecution(owner, eid); str(ex, "status") != "succeeded" {
		t.Fatalf("execution %s", fmtJSON(ex.body))
	}
	billing := c.want(c.do("GET", "/v1/executions/"+eid+"/node-runs/billing", owner, nil), 200, "billing run")
	if out := fmtJSON(billing.body["outputs"].(map[string]any)["main"]); !strings.Contains(out, "My invoice is wrong") || strings.Contains(out, "crashes") {
		t.Errorf("billing outputs %s", out)
	}
	classify := c.want(c.do("GET", "/v1/executions/"+eid+"/node-runs/classify", owner, nil), 200, "classify run")
	m, _ := classify.body["metrics"].(map[string]any)
	if m["inputTokens"] != 200.0 || m["outputTokens"] != 20.0 {
		t.Errorf("metrics %v", m)
	}
	if strings.Contains(fmtJSON(classify.body), "sk-ant-test") {
		t.Error("API key in the node run")
	}

	// An answer outside the schema is retried; both attempts' tokens are spent.
	calls.Store(0)
	start = c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", owner, map[string]any{"input": []any{map[string]any{"text": "flaky ticket"}}}), 202, "run 2")
	eid = str(start, "executionId")
	if ex := c.waitExecution(owner, eid); str(ex, "status") != "succeeded" {
		t.Fatalf("execution 2 %s", fmtJSON(ex.body))
	}
	classify = c.want(c.do("GET", "/v1/executions/"+eid+"/node-runs/classify", owner, nil), 200, "classify run 2")
	if classify.body["attempt"] != 2.0 || calls.Load() != 2 {
		t.Errorf("attempt %v, %d calls", classify.body["attempt"], calls.Load())
	}
}
