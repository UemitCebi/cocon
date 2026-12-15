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
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/nodes/llm"
	"cocon.xebi.io/internal/nodes/pgnode"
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
	c, svc := newServerWith(t, st, registry.New().Register(core.All()...).Register(testrun.Pinned{}, httpnode.New(http.DefaultClient), pgnode.New(netguard.Policy{}), llm.New(http.DefaultClient)).
		RegisterCredentialTypes(pgnode.CredentialType(), llm.CredentialType()))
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
	if ir := inv.InitializeResult(); ir == nil || !strings.Contains(ir.Instructions, `{"project": "`+pid+`"}`) {
		t.Errorf("instructions do not name the project: %v", ir)
	}
	if names := toolNames(t, inv); !slices.Equal(names, []string{"get_approval", "get_execution", "get_node_output", "run_jobs_a", "run_workflow"}) {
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
	for _, want := range []string{"deploy", "describe_node_types", "get_authoring_guide", "export_workflows", "list_workflows", "record_fixture", "run_tests", "validate_workflow"} {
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

	// Onboarding: the guide's own examples pass as written.
	guide, _ := call(t, au, "get_authoring_guide", nil)
	var examples []map[string]any
	for _, part := range strings.Split(guide, "```json\n")[1:] {
		var m map[string]any
		if err := json.Unmarshal([]byte(part[:strings.Index(part, "```")]), &m); err != nil {
			t.Fatalf("guide example: %v", err)
		}
		examples = append(examples, m)
	}
	if len(examples) != 6 {
		t.Fatalf("guide examples: %d", len(examples))
	}
	vat, vatFixture := examples[0], examples[1]
	text, isErr = call(t, au, "run_tests", map[string]any{"workflows": []any{map[string]any{"key": "demo/vat", "definition": vat}},
		"fixtures": []any{map[string]any{"key": "demo/vat", "name": "guide", "fixture": vatFixture}}})
	if isErr || !strings.Contains(text, `"passed": true`) {
		t.Errorf("guide example: %v %s", isErr, text)
	}
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "warehouse", "type": "postgres",
		"data": map[string]any{"host": "db.example.com", "database": "dw", "user": "sync"}}), 201, "credential")
	text, isErr = call(t, au, "run_tests", map[string]any{"workflows": []any{map[string]any{"key": "demo/issues", "definition": examples[2]}},
		"fixtures": []any{map[string]any{"key": "demo/issues", "name": "guide", "fixture": examples[3]}}})
	if isErr || !strings.Contains(text, `"passed": true`) {
		t.Errorf("guide sync example: %v %s", isErr, text)
	}
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "claude", "type": "llmProvider",
		"data": map[string]any{"provider": "anthropic", "apiKey": "sk-ant-unused"}}), 201, "llm credential")
	text, isErr = call(t, au, "run_tests", map[string]any{"workflows": []any{map[string]any{"key": "support/triage", "definition": examples[4]}},
		"fixtures": []any{map[string]any{"key": "support/triage", "name": "guide", "fixture": examples[5]}}})
	if isErr || !strings.Contains(text, `"passed": true`) {
		t.Errorf("guide LLM example: %v %s", isErr, text)
	}

	// The schemas stop malformed input before it reaches cocon; the "="
	// prefix is a warning.
	noVersion := map[string]any{"name": "x", "nodes": []any{}, "connections": []any{}}
	if res, err := au.CallTool(ctx, &mcp.CallToolParams{Name: "validate_workflow", Arguments: map[string]any{"key": "demo/x", "definition": noVersion}}); err == nil && !res.IsError {
		t.Error("a definition without schemaVersion passed the schema")
	}
	prefixed := strings.Replace(mustJSON(t, vat), `"{{ round`, `"={{ round`, 1)
	var prefixedDef map[string]any
	_ = json.Unmarshal([]byte(prefixed), &prefixedDef)
	if text, _ := call(t, au, "validate_workflow", map[string]any{"key": "demo/vat", "definition": prefixedDef}); !strings.Contains(text, "expression_prefix") {
		t.Errorf("no prefix warning: %s", text)
	}

	// run_workflow finds a workflow published after the agent connected.
	inv2, err := mcpSession(t, c, issue(map[string]any{"name": "inv2", "capabilities": []string{"invoke"}}))
	if err != nil {
		t.Fatal(err)
	}
	if text, isErr := call(t, inv2, "run_workflow", map[string]any{"key": "demo/vat", "input": map[string]any{"net": 10}}); !isErr || !strings.Contains(text, "jobs/a") {
		t.Errorf("unpublished: %v %s", isErr, text)
	}
	c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{"workflows": bundle(t, "demo/vat", mustJSON(t, vat)), "publish": true}), 200, "publish vat")
	text, isErr = call(t, inv2, "run_workflow", map[string]any{"key": "demo/vat", "input": []any{map[string]any{"net": 10}, map[string]any{"net": 19.99}}})
	if isErr || !strings.Contains(text, `"gross": 11.9`) || !strings.Contains(text, `"gross": 23.79`) {
		t.Errorf("run_workflow: %v %s", isErr, text)
	}
	if text, isErr := call(t, inv, "run_workflow", map[string]any{"key": "demo/vat"}); !isErr || strings.Contains(text, "demo/vat,") {
		t.Errorf("outside the invoke list: %v %s", isErr, text)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
