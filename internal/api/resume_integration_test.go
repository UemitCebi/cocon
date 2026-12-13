package api_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/store/storetest"
)

const approvalWorkflow = `{"schemaVersion":2,"name":"approve","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"link","name":"Link","type":"core.set@1","params":{"fields":{"url":"{{ execution.resumeUrl }}"}},"settings":{}},
 {"id":"ok","name":"Approve","type":"core.approval@1","settings":{}},
 {"id":"yes","name":"Yes","type":"core.set@1","params":{"fields":{"decision":"yes"}},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"link","toPort":"main"},{"from":"link","fromPort":"main","to":"ok","toPort":"main"},
  {"from":"ok","fromPort":"approved","to":"yes","toPort":"main"}]}`

func TestResume(t *testing.T) {
	st := storetest.Setup(t)
	c, svc := newServer(t, st)
	ctx := context.Background()
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, _, other, err := svc.Bootstrap(ctx, "globex", "Globex", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Ops"}), 201, "project"), "id")
	member := func(email, role string) string {
		u := c.want(c.do("POST", "/v1/users", owner, map[string]any{"email": email, "password": "user-password-1"}), 201, "user")
		c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+str(u, "id"), owner, map[string]any{"role": role}), 200, "member")
		return str(c.want(c.do("POST", "/v1/auth/login", "", map[string]any{"tenant": "acme", "email": email, "password": "user-password-1"}), 200, "login"), "token")
	}
	runnerTok, viewer := member("run@example.com", "runner"), member("view@example.com", "viewer")
	wid := str(c.want(c.do("POST", "/v1/projects/"+pid+"/workflows", owner, map[string]any{"definition": def(t, approvalWorkflow)}), 201, "create"), "id")
	c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", owner, map[string]any{}), 201, "publish")

	waiting := func() string {
		t.Helper()
		id := str(c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", runnerTok, map[string]any{}), 202, "start"), "executionId")
		if ex := c.waitExecution(runnerTok, id); str(ex, "status") != "waiting" {
			t.Fatalf("status %v", ex.body)
		}
		return id
	}

	// Authenticated resume.
	id := waiting()
	c.want(c.do("POST", "/v1/executions/"+id+"/resume", viewer, map[string]any{"data": map[string]any{"approved": true}}), 403, "viewer")
	c.want(c.do("POST", "/v1/executions/"+id+"/resume", other, map[string]any{"data": map[string]any{"approved": true}}), 404, "other tenant")
	c.want(c.do("POST", "/v1/executions/"+id+"/resume", runnerTok, map[string]any{"nodeId": "link"}), 409, "not waiting")
	r := c.want(c.do("POST", "/v1/executions/"+id+"/resume", runnerTok, map[string]any{"data": map[string]any{"approved": true}}), 200, "resume")
	if str(r, "nodeId") != "ok" {
		t.Errorf("resume = %v", r.body)
	}
	if ex := c.waitExecution(runnerTok, id); str(ex, "status") != "succeeded" {
		t.Fatalf("after resume: %v", ex.body)
	}

	// Public resume URL from execution.resumeUrl, as a GET link.
	id = waiting()
	link := c.want(c.do("GET", "/v1/executions/"+id+"/node-runs/link", runnerTok, nil), 200, "link run")
	url, _ := link.body["outputs"].(map[string]any)["main"].([]any)[0].(map[string]any)["url"].(string)
	url = strings.Replace(url, "http://localhost:8080", c.srv.URL, 1)
	if s, _, _ := c.hookRaw("GET", url+"x/ok?approved=true", nil, ""); s != 404 {
		t.Errorf("wrong token: %d", s)
	}
	if s, _, body := c.hookRaw("GET", url+"/ok?approved=true&comment=go", nil, ""); s != 200 || !strings.Contains(body, `"nodeId":"ok"`) {
		t.Fatalf("resume URL: %d %s", s, body)
	}
	if s, _, _ := c.hookRaw("POST", url+"/ok", nil, `{"approved":true}`); s != 409 {
		t.Errorf("second resume: %d", s)
	}
	if ex := c.waitExecution(runnerTok, id); str(ex, "status") != "succeeded" {
		t.Fatalf("after resume URL: %v", ex.body)
	}
	yes := c.want(c.do("GET", "/v1/executions/"+id+"/node-runs/yes", runnerTok, nil), 200, "yes run")
	item := yes.body["outputs"].(map[string]any)["main"].([]any)[0].(map[string]any)
	if item["comment"] != "go" || item["by"] != "resumeUrl" || item["decision"] != "yes" {
		t.Errorf("approved item = %v", item)
	}
}
