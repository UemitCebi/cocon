package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

// fakeShop answers GET /orders/{id} and POST /orders/{id}/refund and keeps
// the refunds it was asked for.
type fakeShop struct {
	*httptest.Server
	mu      sync.Mutex
	refunds []string
}

func newFakeShop(t *testing.T) *fakeShop {
	s := &fakeShop{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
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

// TestProposeWorkflow (ADR 0045 step 2): three traces of a task become a
// draft whose fixtures pass and which, once published, does the task.
func TestProposeWorkflow(t *testing.T) {
	st := storetest.Setup(t)
	c, svc := newServerWith(t, st, registry.New().Register(core.All()...).Register(httpnode.New(http.DefaultClient), testrun.Pinned{}).
		RegisterCredentialTypes(httpnode.CredentialTypes()...))
	_, _, owner, err := svc.Bootstrap(context.Background(), "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	shop := newFakeShop(t)
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Ops"}), 201, "project"), "id")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "shop-api", "type": "httpBearer",
		"data": map[string]any{"token": "s3cret"}}), 201, "credential")
	issue := func(caps ...string) string {
		body := map[string]any{"name": strings.Join(caps, "+"), "capabilities": caps}
		if slices.Contains(caps, "act") {
			body["actTypes"], body["actCredentials"] = []string{"http.request@1"}, []string{"shop-api"}
		}
		return str(c.want(c.do("POST", "/v1/projects/"+pid+"/agent-tokens", owner, body), 201, "agent token"), "token")
	}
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
	var prop struct {
		Key        string           `json:"key"`
		Definition map[string]any   `json:"definition"`
		Fixtures   []map[string]any `json:"fixtures"`
		Issues     []any            `json:"issues"`
		Report     struct {
			Used, Unexplained, NotCovered []any
			Inputs                        []string
		} `json:"report"`
	}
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
