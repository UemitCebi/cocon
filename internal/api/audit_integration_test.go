package api_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

// TestAuditLog: agents' requests and people's changes are recorded, MCP
// tool calls group their changing API calls, only admins read the log, and
// an action that cannot be audited is refused (ADR 0030).
func TestAuditLog(t *testing.T) {
	st, url := storetest.SetupURL(t)
	c, svc := newServerWith(t, st, registry.New().Register(core.All()...).Register(testrun.Pinned{}))
	ctx := context.Background()
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Ops"}), 201, "project"), "id")
	a := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{
		"workflows": bundle(t, "jobs/a", strings.Replace(agentWF, "%s", "A", 1)), "publish": true}), 200, "deploy"))["jobs/a"]["workflowId"].(string)
	issued := c.want(c.do("POST", "/v1/projects/"+pid+"/agent-tokens", owner, map[string]any{"name": "bot", "capabilities": []string{"invoke", "diagnose"}}), 201, "agent token")
	agent, agentID := str(issued, "token"), str(issued, "id")

	u := c.want(c.do("POST", "/v1/users", owner, map[string]any{"email": "eng@example.com", "password": "user-password-1"}), 201, "user")
	c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+str(u, "id"), owner, map[string]any{"role": "runner"}), 200, "member")
	eng := str(c.want(c.do("POST", "/v1/auth/login", "", map[string]any{"tenant": "acme", "email": "eng@example.com", "password": "user-password-1"}), 200, "login"), "token")

	log := func(query string) []map[string]any {
		t.Helper()
		return itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/audit"+query, owner, nil), 200, "audit"))
	}
	before := len(log(""))

	// People's reads are not recorded; agents' reads and failures are.
	c.want(c.do("GET", "/v1/workflows/"+a, owner, nil), 200, "person read")
	c.want(c.do("GET", "/v1/workflows/"+a, agent, nil), 200, "agent read")
	c.want(c.do("POST", "/v1/workflows/"+a+"/rollback", agent, map[string]any{}), 403, "agent rollback")
	got := log("")
	if len(got) != before+2 {
		t.Fatalf("recorded %d events, want %d: %v", len(got), before+2, got)
	}
	del, read := got[0], got[1]
	if del["action"] != "POST /v1/workflows/{id}/rollback" || del["status"] != float64(403) || del["errorCode"] == "" ||
		del["tokenId"] != agentID || del["tokenKind"] != "agent" || del["projectId"] != pid || del["via"] != "api" {
		t.Errorf("refused delete %v", del)
	}
	if read["action"] != "GET /v1/workflows/{id}" || read["status"] != float64(200) || read["targets"].(map[string]any)["id"] != a ||
		len(read["capabilities"].([]any)) != 2 || read["finishedAt"] == nil {
		t.Errorf("agent read %v", read)
	}

	// A run's content is a hash, not the input.
	c.want(c.do("POST", "/v1/workflows/"+a+"/executions", agent, map[string]any{"input": map[string]any{"secret": "s3cret"}}), 202, "agent run")
	run := log("?limit=1")[0]
	if run["requestSha256"] == nil || run["requestBytes"] == nil || run["targets"].(map[string]any)["location"] == nil {
		t.Errorf("run %v", run)
	}

	// An MCP tool call is one event; its changing API call is a child,
	// its reads are not recorded on their own.
	s, err := mcpSession(t, c, agent)
	if err != nil {
		t.Fatal(err)
	}
	if text, isErr := call(t, s, "run_jobs_a", map[string]any{"input": map[string]any{"n": 1}}); isErr {
		t.Fatalf("run tool: %s", text)
	}
	mcpEvents := log("?via=mcp")
	if len(mcpEvents) != 2 {
		t.Fatalf("mcp events %v", mcpEvents)
	}
	start, tool := mcpEvents[0], mcpEvents[1]
	if tool["action"] != "mcp run_jobs_a" || tool["parentId"] != nil || tool["status"] != float64(200) ||
		start["action"] != "POST /v1/workflows/{id}/executions" || start["parentId"] != tool["id"] {
		t.Errorf("tool %v start %v", tool, start)
	}

	// Paging, filters, and who may read.
	p1 := c.want(c.do("GET", "/v1/projects/"+pid+"/audit?limit=2", owner, nil), 200, "page 1")
	cursor, _ := p1.body["nextCursor"].(string)
	p2 := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/audit?limit=2&cursor="+cursor, owner, nil), 200, "page 2"))
	if cursor == "" || len(p2) != 2 || p2[0]["id"] != log("")[2]["id"] {
		t.Errorf("paging: %q %v", cursor, p2)
	}
	if got := log("?tokenId=" + agentID); len(got) != 5 {
		t.Errorf("token filter: %d", len(got))
	}
	if got := log("?since=" + time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); len(got) != 0 {
		t.Errorf("since filter: %d", len(got))
	}
	c.want(c.do("GET", "/v1/projects/"+pid+"/audit?via=x", owner, nil), 400, "bad via")
	c.want(c.do("GET", "/v1/projects/"+pid+"/audit?cursor=x", owner, nil), 400, "bad cursor")
	c.want(c.do("GET", "/v1/projects/"+pid+"/audit", eng, nil), 403, "runner reads the log")
	c.want(c.do("GET", "/v1/audit", eng, nil), 403, "member reads the tenant log")
	if r := c.do("GET", "/v1/projects/"+pid+"/audit", agent, nil); r.status != 403 && r.status != 404 {
		t.Errorf("agent reads the log: %d", r.status)
	}
	c.want(c.do("GET", "/v1/audit", agent, nil), 403, "agent reads the tenant log")
	tenantLog := itemsOf(c.want(c.do("GET", "/v1/audit?via=api&limit=200", owner, nil), 200, "tenant log"))
	var people bool
	for _, e := range tenantLog {
		if e["action"] == "POST /v1/users" {
			people = true
			if e["requestSha256"] != nil {
				t.Error("a password body was hashed into the log")
			}
		}
	}
	if !people {
		t.Error("a person's change is missing from the tenant log")
	}

	// Fail closed: no audit, no action.
	super, err := pgx.Connect(ctx, storetest.WithUser(t, url, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	if _, err := super.Exec(ctx, "REVOKE INSERT ON audit_events FROM cocon_app"); err != nil {
		t.Fatal(err)
	}
	if r := c.want(c.do("POST", "/v1/workflows/"+a+"/executions", agent, map[string]any{}), 503, "unaudited run"); str(r, "code") != "audit_unavailable" {
		t.Errorf("code %v", r.body)
	}
	c.want(c.do("GET", "/v1/workflows/"+a, owner, nil), 200, "person read without audit")
	if text, isErr := call(t, s, "run_jobs_a", map[string]any{}); !isErr || !strings.Contains(text, "audited") {
		t.Errorf("unaudited tool call: %v %s", isErr, text)
	}
	if _, err := super.Exec(ctx, "GRANT INSERT ON audit_events TO cocon_app"); err != nil {
		t.Fatal(err)
	}
	execs := itemsOf(c.want(c.do("GET", "/v1/workflows/"+a+"/executions", owner, nil), 200, "executions"))
	if len(execs) != 2 {
		t.Errorf("executions %d, want 2 (refused runs must not start)", len(execs))
	}
}
