package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

// bearerTransport adds a token to every request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func mcpSession(t *testing.T, c client, token string) (*mcp.ClientSession, error) {
	t.Helper()
	cl := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1"}, nil)
	return cl.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: c.srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearerTransport{token}}, MaxRetries: -1}, nil)
}

func toolNames(t *testing.T, s *mcp.ClientSession) []string {
	t.Helper()
	res, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	slices.Sort(names)
	return names
}

// call runs a tool and returns its text and whether it was an error.
func call(t *testing.T, s *mcp.ClientSession, name string, args any) (string, bool) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

func TestMCP(t *testing.T) {
	st := storetest.Setup(t)
	c, svc := newServerWith(t, st, registry.New().Register(core.All()...).Register(testrun.Pinned{}))
	ctx := context.Background()
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Ops"}), 201, "project"), "id")
	wfA, wfB := strings.Replace(agentWF, "%s", "A", 1), strings.Replace(agentWF, "%s", "B", 1)
	got := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{
		"workflows": bundle(t, "jobs/a", wfA, "jobs/b", wfB), "publish": true}), 200, "deploy"))
	a := got["jobs/a"]["workflowId"].(string)
	issue := func(body map[string]any) string {
		return str(c.want(c.do("POST", "/v1/projects/"+pid+"/agent-tokens", owner, body), 201, "agent token"), "token")
	}

	// Only agent tokens.
	if _, err := mcpSession(t, c, owner); err == nil {
		t.Error("a personal token connected")
	}
	if _, err := mcpSession(t, c, "cca_nope"); err == nil {
		t.Error("an invalid token connected")
	}

	// invoke limited to A: its run tool and the execution tools.
	inv, err := mcpSession(t, c, issue(map[string]any{"name": "inv", "capabilities": []string{"invoke"}, "workflows": []string{a}}))
	if err != nil {
		t.Fatal(err)
	}
	if names := toolNames(t, inv); !slices.Equal(names, []string{"get_execution", "get_node_output", "run_jobs_a"}) {
		t.Fatalf("invoke tools %v", names)
	}
	text, isErr := call(t, inv, "run_jobs_a", map[string]any{"input": map[string]any{"order": 42}})
	var run struct {
		ExecutionID string                                 `json:"executionId"`
		Status      string                                 `json:"status"`
		Outputs     map[string]map[string][]map[string]any `json:"outputs"`
	}
	if isErr || json.Unmarshal([]byte(text), &run) != nil || run.Status != "succeeded" || run.Outputs["n"]["main"][0]["order"] != float64(42) {
		t.Fatalf("run: %v %s", isErr, text)
	}
	if text, isErr := call(t, inv, "get_execution", map[string]any{"executionId": "../users"}); !isErr || !strings.Contains(text, "not a UUID") {
		t.Errorf("path injection: %s", text)
	}

	// author: read, export, validate, deploy drafts, test; no run tools.
	au, err := mcpSession(t, c, issue(map[string]any{"name": "au", "capabilities": []string{"author"}}))
	if err != nil {
		t.Fatal(err)
	}
	names := toolNames(t, au)
	for _, want := range []string{"deploy", "describe_node_types", "export_workflows", "list_workflows", "record_fixture", "run_tests", "validate_workflow"} {
		if !slices.Contains(names, want) {
			t.Errorf("author lacks %s: %v", want, names)
		}
	}
	if slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, "run_jobs") }) {
		t.Errorf("author can run: %v", names)
	}
	var def map[string]any
	_ = json.Unmarshal([]byte(wfA), &def)
	bad := map[string]any{"schemaVersion": 2, "name": "Bad", "nodes": []any{map[string]any{"id": "t", "name": "t", "type": "core.nope@1", "settings": map[string]any{}}}, "connections": []any{}}
	if text, isErr := call(t, au, "validate_workflow", map[string]any{"key": "jobs/c", "definition": bad}); isErr || !strings.Contains(text, "core.nope@1") {
		t.Errorf("validate: %v %s", isErr, text)
	}
	if text, isErr := call(t, au, "deploy", map[string]any{"workflows": []any{map[string]any{"key": "jobs/c", "definition": bad}}}); !isErr || !strings.Contains(text, "nothing was saved") {
		t.Errorf("invalid deploy: %v %s", isErr, text)
	}
	if text, isErr := call(t, au, "deploy", map[string]any{"workflows": []any{map[string]any{"key": "jobs/c", "definition": def}}}); isErr || !strings.Contains(text, `"applied": true`) {
		t.Errorf("deploy: %v %s", isErr, text)
	}
	text, isErr = call(t, au, "run_tests", map[string]any{"workflows": []any{map[string]any{"key": "jobs/c", "definition": def}},
		"fixtures": []any{map[string]any{"key": "jobs/c", "name": "passes", "fixture": map[string]any{"input": map[string]any{"x": 1},
			"expect": map[string]any{"nodes": map[string]any{"n": map[string]any{"main": map[string]any{"items": []any{map[string]any{"x": 1}}}}}}}}}})
	if isErr || !strings.Contains(text, `"passed": true`) {
		t.Errorf("run_tests: %v %s", isErr, text)
	}
	if text, _ := call(t, au, "describe_node_types", nil); !strings.Contains(text, `"core.noop@1"`) || strings.Contains(text, `"params"`) {
		t.Errorf("node type summary: %s", text)
	}
	if text, _ := call(t, au, "describe_node_types", map[string]any{"types": []string{"core.set@1"}}); !strings.Contains(text, "keepOtherFields") {
		t.Errorf("node type detail: %s", text)
	}
	if text, isErr := call(t, au, "record_fixture", map[string]any{"executionId": run.ExecutionID}); isErr || !strings.Contains(text, `"order": 42`) {
		t.Errorf("record_fixture: %v %s", isErr, text)
	}
	if ws := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/workflows", owner, nil), 200, "list")); len(ws) != 3 {
		t.Errorf("the author's draft was not saved: %d workflows", len(ws))
	} else {
		for _, w := range ws {
			if w["key"] == "jobs/c" && w["publishedVersionId"] != nil {
				t.Error("an agent published")
			}
		}
	}
}
