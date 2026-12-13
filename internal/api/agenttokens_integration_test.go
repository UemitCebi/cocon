package api_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

const agentWF = `{"schemaVersion":2,"name":"%s","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"n","name":"Next","type":"core.noop@1","settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"n","toPort":"main"}]}`

func TestAgentTokens(t *testing.T) {
	st := storetest.Setup(t)
	c, svc := newServerWith(t, st, registry.New().Register(core.All()...).Register(testrun.Pinned{}))
	ctx := context.Background()
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Ops"}), 201, "project"), "id")
	other := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Other"}), 201, "other project"), "id")
	wfA, wfB := strings.Replace(agentWF, "%s", "A", 1), strings.Replace(agentWF, "%s", "B", 1)
	got := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{
		"workflows": bundle(t, "jobs/a", wfA, "jobs/b", wfB), "publish": true}), 200, "deploy"))
	a, b := got["jobs/a"]["workflowId"].(string), got["jobs/b"]["workflowId"].(string)
	otherWF := entries(c.want(c.do("POST", "/v1/projects/"+other+"/deploy", owner, map[string]any{
		"workflows": bundle(t, "jobs/x", wfA)}), 200, "deploy other"))["jobs/x"]["workflowId"].(string)

	// A person with the runner role.
	u := c.want(c.do("POST", "/v1/users", owner, map[string]any{"email": "eng@example.com", "password": "user-password-1"}), 201, "user")
	c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+str(u, "id"), owner, map[string]any{"role": "runner"}), 200, "member")
	eng := str(c.want(c.do("POST", "/v1/auth/login", "", map[string]any{"tenant": "acme", "email": "eng@example.com", "password": "user-password-1"}), 200, "login"), "token")

	tokens := "/v1/projects/" + pid + "/agent-tokens"
	issue := func(by string, body map[string]any, status int, what string) string {
		t.Helper()
		return str(c.want(c.do("POST", tokens, by, body), status, what), "token")
	}
	// Issuing: only capabilities the issuer holds, valid workflows.
	issue(eng, map[string]any{"name": "too much", "capabilities": []string{"author"}}, 403, "runner cannot grant author")
	issue(owner, map[string]any{"name": "x", "capabilities": []string{"publish"}}, 400, "unknown capability")
	issue(owner, map[string]any{"name": "x", "capabilities": []string{}}, 400, "no capability")
	issue(owner, map[string]any{"name": "x", "capabilities": []string{"invoke"}, "workflows": []string{otherWF}}, 400, "foreign workflow")
	issue(owner, map[string]any{"name": "x", "capabilities": []string{"diagnose"}, "workflows": []string{a}}, 400, "workflows without invoke")
	invokeA := issue(owner, map[string]any{"name": "runs A", "capabilities": []string{"invoke"}, "workflows": []string{a}}, 201, "invoke token")
	if !strings.HasPrefix(invokeA, "cca_") {
		t.Fatalf("token %q", invokeA)
	}
	engTok := issue(eng, map[string]any{"name": "eng diag", "capabilities": []string{"invoke", "diagnose"}}, 201, "runner token")

	// An invoke token limited to A sees and runs only A, published.
	if ws := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/workflows", invokeA, nil), 200, "list")); len(ws) != 1 || ws[0]["id"] != a {
		t.Errorf("listed %v", ws)
	}
	c.want(c.do("GET", "/v1/workflows/"+b, invokeA, nil), 404, "other workflow hidden")
	c.want(c.do("POST", "/v1/workflows/"+a+"/executions", invokeA, map[string]any{}), 202, "run A")
	c.want(c.do("POST", "/v1/workflows/"+a+"/executions", invokeA, map[string]any{"version": "draft"}), 403, "no drafts")
	c.want(c.do("POST", "/v1/workflows/"+b+"/executions", invokeA, map[string]any{}), 404, "run B")
	c.want(c.do("GET", "/v1/projects/"+pid+"/export", invokeA, nil), 403, "no export")
	c.want(c.do("GET", "/v1/workflows/"+otherWF, invokeA, nil), 404, "other project")
	c.want(c.do("GET", "/v1/projects/"+other+"/workflows", invokeA, nil), 404, "other project list")
	if ps := itemsOf(c.want(c.do("GET", "/v1/projects", invokeA, nil), 200, "projects")); len(ps) != 1 || ps[0]["id"] != pid {
		t.Errorf("projects %v", ps)
	}
	// Nothing outside its scope: people, tokens, tenant, credentials.
	for _, x := range []struct{ method, path string }{
		{"GET", "/v1/users"}, {"GET", "/v1/me/tokens"}, {"POST", "/v1/me/tokens"}, {"GET", tokens},
		{"GET", "/v1/projects/" + pid + "/members"}, {"GET", "/v1/projects/" + pid + "/credentials"},
		{"PATCH", "/v1/tenant"}, {"POST", "/v1/projects"},
	} {
		body := map[string]any{"name": "x"}
		if r := c.do(x.method, x.path, invokeA, body); r.status != 403 && r.status != 400 {
			t.Errorf("%s %s: %d", x.method, x.path, r.status)
		}
	}
	c.want(c.do("POST", tokens, invokeA, map[string]any{"name": "child", "capabilities": []string{"invoke"}}), 403, "agents issue no tokens")
	c.want(c.do("PUT", "/v1/me/password", invokeA, map[string]any{"currentPassword": "", "newPassword": "another-password-1"}), 403, "no password")

	// Author: drafts and tests, never publish or run.
	author := issue(owner, map[string]any{"name": "author", "capabilities": []string{"author"}}, 201, "author token")
	c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", author, map[string]any{"workflows": bundle(t, "jobs/c", wfA)}), 200, "author deploys drafts")
	c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", author, map[string]any{"workflows": bundle(t, "jobs/c", wfA), "publish": true}), 403, "author cannot publish")
	c.want(c.do("POST", "/v1/workflows/"+a+"/executions", author, map[string]any{}), 403, "author cannot run")
	c.want(c.do("POST", "/v1/projects/"+pid+"/tests", author, map[string]any{"workflows": bundle(t, "jobs/a", wfA),
		"fixtures": []any{map[string]any{"key": "jobs/a", "name": "f", "fixture": map[string]any{"expect": map[string]any{}}}}}), 200, "author tests")

	// The token shrinks with its issuer's role, and dies with the user.
	c.want(c.do("POST", "/v1/workflows/"+b+"/executions", engTok, map[string]any{}), 202, "runner token runs")
	c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+str(u, "id"), owner, map[string]any{"role": "viewer"}), 200, "demote")
	c.want(c.do("POST", "/v1/workflows/"+b+"/executions", engTok, map[string]any{}), 403, "demoted issuer")
	c.want(c.do("GET", "/v1/workflows/"+b, engTok, nil), 200, "still reads")

	// Listing: admins see every token, others their own; revoking.
	if ts := itemsOf(c.want(c.do("GET", tokens, owner, nil), 200, "admin list")); len(ts) != 3 {
		t.Errorf("admin sees %d tokens", len(ts))
	}
	mine := itemsOf(c.want(c.do("GET", tokens, eng, nil), 200, "own list"))
	if len(mine) != 1 || mine[0]["name"] != "eng diag" || jsonStr(t, mine[0]["capabilities"]) != `["invoke","diagnose"]` {
		t.Errorf("own tokens %v", mine)
	}
	c.want(c.do("DELETE", tokens+"/"+str(resp{body: mine[0]}, "id"), owner, nil), 204, "admin revokes")
	c.want(c.do("GET", "/v1/me", engTok, nil), 401, "revoked token")
}
