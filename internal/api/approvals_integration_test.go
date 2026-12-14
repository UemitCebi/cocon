package api_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

// TestApprovals: policies gate agents' runs, deploys and publishes; a
// person approves or rejects; approved requests replay as the agent token
// and only if nothing changed; requests expire; a policy can start a
// notification workflow; the trail is audited (ADR 0031).
func TestApprovals(t *testing.T) {
	st, url := storetest.SetupURL(t)
	c, svc := newServerWith(t, st, registry.New().Register(core.All()...).Register(testrun.Pinned{}))
	ctx := context.Background()
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Ops"}), 201, "project"), "id")
	other := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Other"}), 201, "other"), "id")
	wf := func(name string) string { return strings.Replace(agentWF, "%s", name, 1) }
	changed := func(name string, v int) string {
		return strings.Replace(wf(name), `"nodes":[`, `"settings":{"vars":{"v":`+string(rune('0'+v))+`}},"nodes":[`, 1)
	}
	got := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{
		"workflows": bundle(t, "jobs/a", wf("A"), "jobs/b", wf("B"), "ops/notify", wf("Notify")), "publish": true}), 200, "deploy"))
	a, b, notify := got["jobs/a"]["workflowId"].(string), got["jobs/b"]["workflowId"].(string), got["ops/notify"]["workflowId"].(string)
	otherWF := entries(c.want(c.do("POST", "/v1/projects/"+other+"/deploy", owner, map[string]any{
		"workflows": bundle(t, "x/y", wf("X"))}), 200, "deploy other"))["x/y"]["workflowId"].(string)

	issue := func(name string, caps ...string) (string, string) {
		r := c.want(c.do("POST", "/v1/projects/"+pid+"/agent-tokens", owner, map[string]any{"name": name, "capabilities": caps}), 201, "token")
		return str(r, "token"), str(r, "id")
	}
	bot, botID := issue("bot", "invoke", "author")
	spy, _ := issue("spy", "invoke", "diagnose")
	u := c.want(c.do("POST", "/v1/users", owner, map[string]any{"email": "eng@example.com", "password": "user-password-1"}), 201, "user")
	c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+str(u, "id"), owner, map[string]any{"role": "editor"}), 200, "member")
	eng := str(c.want(c.do("POST", "/v1/auth/login", "", map[string]any{"tenant": "acme", "email": "eng@example.com", "password": "user-password-1"}), 200, "login"), "token")

	policies := "/v1/projects/" + pid + "/approval-policies/"
	runs := func(wfID string) int {
		return len(itemsOf(c.want(c.do("GET", "/v1/workflows/"+wfID+"/executions", owner, nil), 200, "executions")))
	}
	request := func(token, method, path string, body any) map[string]any {
		t.Helper()
		r := c.want(c.do(method, path, token, body), 202, "gated "+path)
		ap, _ := r.body["approval"].(map[string]any)
		if ap == nil || ap["status"] != "pending" || r.header.Get("Location") != "/v1/approvals/"+ap["id"].(string) {
			t.Fatalf("not an approval: %v %v", r.body, r.header)
		}
		return ap
	}
	decide := func(id, verb string, status int) resp {
		t.Helper()
		return c.want(c.do("POST", "/v1/approvals/"+id+"/"+verb, owner, map[string]any{"comment": "ok"}), status, verb)
	}

	// Policies: project admins set them; everyone in the project reads them.
	c.want(c.do("PUT", policies+"run", bot, map[string]any{}), 403, "agent sets a policy")
	c.want(c.do("PUT", policies+"run", eng, map[string]any{}), 403, "editor sets a policy")
	c.want(c.do("PUT", policies+"nope", owner, map[string]any{}), 400, "bad action")
	c.want(c.do("PUT", policies+"run", owner, map[string]any{"expiresAfter": "10s"}), 400, "short expiry")
	c.want(c.do("PUT", policies+"run", owner, map[string]any{"workflows": []string{otherWF}}), 400, "foreign workflow")
	pol := c.want(c.do("PUT", policies+"run", owner, map[string]any{"workflows": []string{a}, "expiresAfter": "1h",
		"notifyWorkflowId": notify}), 200, "run policy")
	if pol.body["expiresAfter"] != "1h0m0s" || pol.body["action"] != "run" {
		t.Errorf("policy %v", pol.body)
	}
	if ps := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/approval-policies", bot, nil), 200, "agent lists")); len(ps) != 1 {
		t.Errorf("policies %v", ps)
	}

	// Runs: an agent's run of a covered workflow waits; others do not, and
	// people are never gated.
	before := runs(a)
	ap := request(bot, "POST", "/v1/workflows/"+a+"/executions", map[string]any{"input": map[string]any{"x": 1}})
	c.want(c.do("POST", "/v1/workflows/"+b+"/executions", bot, map[string]any{}), 202, "uncovered run")
	c.want(c.do("POST", "/v1/workflows/"+a+"/executions", owner, map[string]any{}), 202, "person run")
	if n := runs(a); n != before+1 {
		t.Errorf("runs of a: %d, want %d", n, before+1)
	}
	summary := ap["summary"].(map[string]any)
	if summary["key"] != "jobs/a" || ap["action"] != "run" || ap["tokenId"] != botID {
		t.Errorf("approval %v", ap)
	}

	// The notification workflow ran with the approval.
	waitFor(t, func() bool {
		for _, e := range itemsOf(c.want(c.do("GET", "/v1/workflows/"+notify+"/executions", owner, nil), 200, "notify runs")) {
			if e["mode"] == "approval" {
				return true
			}
		}
		return false
	})

	// Who sees and decides.
	id := ap["id"].(string)
	if g := c.want(c.do("GET", "/v1/approvals/"+id, bot, nil), 200, "own approval"); g.body["request"] == nil {
		t.Error("the agent does not see its request")
	}
	c.want(c.do("GET", "/v1/approvals/"+id, spy, nil), 404, "another agent's approval")
	c.want(c.do("GET", "/v1/approvals/"+id, eng, nil), 403, "editor reads approvals")
	c.want(c.do("POST", "/v1/approvals/"+id+"/approve", bot, nil), 403, "agent approves")
	c.want(c.do("POST", "/v1/approvals/"+id+"/approve", eng, nil), 403, "editor approves")
	if items := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/approvals?status=pending", owner, nil), 200, "pending")); len(items) != 1 {
		t.Errorf("pending %v", items)
	}
	if items := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/approvals", spy, nil), 200, "spy list")); len(items) != 0 {
		t.Errorf("an agent sees others' approvals: %v", items)
	}

	// Approve: the run happens, as the agent, once.
	done := decide(id, "approve", 200).body
	result, _ := done["result"].(map[string]any)
	if done["status"] != "approved" || done["resultStatus"] != float64(202) || result["executionId"] == nil || done["request"] != nil ||
		done["comment"] != "ok" || done["decidedBy"] == nil {
		t.Fatalf("approved %v", done)
	}
	if n := runs(a); n != before+2 {
		t.Errorf("runs of a after approval: %d", n)
	}
	if r := decide(id, "approve", 409); str(r, "code") != "approval_closed" {
		t.Errorf("approved twice: %v", r.body)
	}

	// Reject: nothing runs.
	rej := request(bot, "POST", "/v1/workflows/"+a+"/executions", map[string]any{})
	if d := decide(rej["id"].(string), "reject", 200).body; d["status"] != "rejected" || d["result"] != nil {
		t.Errorf("rejected %v", d)
	}
	if n := runs(a); n != before+2 {
		t.Errorf("a rejected run ran: %d", n)
	}

	// Stale: the published version changed after the request.
	stale := request(bot, "POST", "/v1/workflows/"+a+"/executions", map[string]any{})
	c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{"workflows": bundle(t, "jobs/a", changed("A", 2)), "publish": true}), 200, "republish")
	d := decide(stale["id"].(string), "approve", 200).body
	if d["status"] != "failed" || d["resultStatus"] != float64(409) || d["result"].(map[string]any)["code"] != "approval_stale" {
		t.Errorf("stale %v", d)
	}
	if n := runs(a); n != before+2 {
		t.Errorf("a stale run ran: %d", n)
	}

	// Publish: agents need a publish policy, then they can request it.
	c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", bot, map[string]any{"workflows": bundle(t, "jobs/b", changed("B", 3))}), 200, "agent drafts b")
	if r := c.want(c.do("POST", "/v1/workflows/"+b+"/publish", bot, map[string]any{}), 403, "publish without policy"); !strings.Contains(str(r, "message"), "approval policy") {
		t.Errorf("hint %v", r.body)
	}
	c.want(c.do("PUT", policies+"publish", owner, nil), 200, "publish policy")
	wasLive := str(c.want(c.do("GET", "/v1/workflows/"+b, owner, nil), 200, "b"), "publishedVersionId")
	pub := request(bot, "POST", "/v1/workflows/"+b+"/publish", map[string]any{"message": "vars"})
	if d := decide(pub["id"].(string), "approve", 200).body; d["status"] != "approved" || d["resultStatus"] != float64(201) {
		t.Errorf("publish %v", d)
	}
	if now := str(c.want(c.do("GET", "/v1/workflows/"+b, owner, nil), 200, "b"), "publishedVersionId"); now == wasLive || now == "" {
		t.Errorf("b not published: %s", now)
	}

	// Deploy: changing an existing workflow waits; creating one does not;
	// a dry run never does.
	c.want(c.do("PUT", policies+"deploy", owner, map[string]any{}), 200, "deploy policy")
	c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", bot, map[string]any{"workflows": bundle(t, "jobs/new", wf("New"))}), 200, "create")
	c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", bot, map[string]any{"workflows": bundle(t, "jobs/b", changed("B", 4)), "dryRun": true}), 200, "dry run")
	dep := request(bot, "POST", "/v1/projects/"+pid+"/deploy", map[string]any{"workflows": bundle(t, "jobs/b", changed("B", 4))})
	if d := decide(dep["id"].(string), "approve", 200).body; d["status"] != "approved" || d["result"].(map[string]any)["applied"] != true {
		t.Errorf("deploy %v", d)
	}

	// "live" fixture nodes: only where the agent could run the workflow
	// without a person anyway.
	gateWF := `{"schemaVersion":2,"name":"%s","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"ap","name":"Ask","type":"core.approval@1","params":{"timeout":"1s"},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"ap","toPort":"main"}]}`
	liveTest := func(token, key string) string {
		t.Helper()
		r := c.want(c.do("POST", "/v1/projects/"+pid+"/tests", token, map[string]any{
			"workflows": bundle(t, key, strings.Replace(gateWF, "%s", key, 1)),
			"fixtures":  []any{map[string]any{"key": key, "name": "live", "fixture": map[string]any{"live": []string{"ap"}, "timeout": "2s", "expect": map[string]any{}}}}}), 200, "tests")
		res, _ := r.body["results"].([]any)
		e, _ := res[0].(map[string]any)["error"].(string)
		return e
	}
	writer, _ := issue("writer", "author")
	if e := liveTest(bot, "jobs/a"); !strings.Contains(e, "run approval policy") {
		t.Errorf("live under a run policy: %q", e)
	}
	if e := liveTest(writer, "jobs/b"); !strings.Contains(e, "invoke capability") {
		t.Errorf("live without invoke: %q", e)
	}
	refused := func(e string) bool { return strings.Contains(e, "pin them instead") }
	if e := liveTest(bot, "jobs/b"); refused(e) {
		t.Errorf("live where the agent may run freely: %q", e)
	}
	if e := liveTest(bot, "jobs/fresh"); refused(e) {
		t.Errorf("live in a new workflow: %q", e)
	}
	if e := liveTest(owner, "jobs/a"); refused(e) {
		t.Errorf("people are not limited: %q", e)
	}

	// MCP: a gated run tool answers with the approval; get_approval follows it.
	s, err := mcpSession(t, c, spy)
	if err != nil {
		t.Fatal(err)
	}
	text, isErr := call(t, s, "run_jobs_a", map[string]any{"input": map[string]any{"x": 2}})
	var gated struct {
		Approval struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"approval"`
	}
	if isErr || json.Unmarshal([]byte(text), &gated) != nil || gated.Approval.Status != "pending" {
		t.Fatalf("gated tool: %v %s", isErr, text)
	}
	if text, isErr := call(t, s, "get_approval", map[string]any{"approvalId": gated.Approval.ID}); isErr || !strings.Contains(text, `"pending"`) {
		t.Errorf("get_approval: %v %s", isErr, text)
	}
	if text, isErr := call(t, s, "list_approval_policies", nil); isErr || !strings.Contains(text, `"publish"`) {
		t.Errorf("list_approval_policies: %v %s", isErr, text)
	}
	decide(gated.Approval.ID, "reject", 200)

	// Audit: the replay is a child of the person's approve event.
	replays := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/audit?via=approval", owner, nil), 200, "audit"))
	if len(replays) < 3 || replays[0]["parentId"] == nil || replays[0]["tokenId"] != botID {
		t.Errorf("replays %v", replays)
	}

	// Expiry: past expiresAt nothing can be decided; retention marks it.
	exp := request(bot, "POST", "/v1/workflows/"+a+"/executions", map[string]any{})
	super, err := pgx.Connect(ctx, storetest.WithUser(t, url, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = super.Close(ctx) }()
	if _, err := super.Exec(ctx, "UPDATE approvals SET expires_at = now() - interval '1 second' WHERE id = $1", exp["id"]); err != nil {
		t.Fatal(err)
	}
	if g := c.want(c.do("GET", "/v1/approvals/"+exp["id"].(string), owner, nil), 200, "expired").body; g["status"] != "expired" || g["request"] != nil {
		t.Errorf("expired %v", g)
	}
	decide(exp["id"].(string), "approve", 409)
	if n, err := st.PruneApprovals(ctx, 100); err != nil || n != 1 {
		t.Errorf("prune: %d %v", n, err)
	}

	// A revoked token's approved request does nothing.
	rev := request(bot, "POST", "/v1/workflows/"+a+"/executions", map[string]any{})
	c.want(c.do("DELETE", "/v1/projects/"+pid+"/agent-tokens/"+botID, owner, nil), 204, "revoke")
	if d := decide(rev["id"].(string), "approve", 200).body; d["status"] != "failed" || d["result"].(map[string]any)["code"] != "token_unusable" {
		t.Errorf("revoked %v", d)
	}
	if n := runs(a); n != before+2 {
		t.Errorf("runs of a at the end: %d", n)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
