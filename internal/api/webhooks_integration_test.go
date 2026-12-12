package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/api"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/codenode"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/nodes/webhook"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
)

// hookWorkflow: authenticated webhook → Set → Respond to Webhook.
const hookWorkflow = `{"schemaVersion":2,"name":"orders hook","nodes":[
 {"id":"in","name":"Order","type":"core.webhookTrigger@1","params":{"path":"orders","responseMode":"responseNode"},"credentials":{"auth":{"id":"%s"}},"settings":{}},
 {"id":"calc","name":"Calc","type":"core.set@1","params":{"fields":{"qty":"{{ json.body.qty }}","total":"{{ json.body.qty * 2 }}"},"keepOtherFields":false},"settings":{}},
 {"id":"answer","name":"Answer","type":"core.respondToWebhook@1","params":{"statusCode":201,"headers":{"X-Kind":"order"}},"settings":{}}],
 "connections":[{"from":"in","fromPort":"main","to":"calc","toPort":"main"},{"from":"calc","fromPort":"main","to":"answer","toPort":"main"}]}`

// echoWorkflow: open webhook with a generated path → Set; %s are extra
// trigger params.
const echoWorkflow = `{"schemaVersion":2,"name":"echo","nodes":[
 {"id":"in","name":"In","type":"core.webhookTrigger@1","params":{%s},"settings":{}},
 {"id":"echo","name":"Echo","type":"core.set@1","params":{"fields":{"seen":"{{ json.query.n }}"},"keepOtherFields":false},"settings":{}}],
 "connections":[{"from":"in","fromPort":"main","to":"echo","toPort":"main"}]}`

// hookRaw sends a raw request to a webhook URL.
func (c client) hookRaw(method, url string, headers map[string]string, body string) (int, http.Header, string) {
	c.t.Helper()
	req, err := http.NewRequestWithContext(c.t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := c.srv.Client().Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header, string(b)
}

func TestWebhooks(t *testing.T) {
	st := storetest.Setup(t)
	reg := registry.New().Register(core.All()...).Register(codenode.New(), webhook.Trigger{}, webhook.Respond{}).
		RegisterCredentialTypes(httpnode.CredentialTypes()...).RegisterCredentialTypes(webhook.CredentialTypes()...)
	var base string
	c, svc := newServerWith(t, st, reg, func(d *api.Deps) {
		d.Events = store.NewExecutionEvents(st)
		d.Webhooks = api.WebhookConfig{MaxBody: 2048, ResponseTimeout: time.Second}
	})
	base = c.srv.URL
	ctx := context.Background()

	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, _, other, err := svc.Bootstrap(ctx, "globex", "Globex", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Shop"}), 201, "project"), "id")
	viewerUser := c.want(c.do("POST", "/v1/users", owner, map[string]any{"email": "v@example.com", "password": "user-password-1"}), 201, "user")
	c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+str(viewerUser, "id"), owner, map[string]any{"role": "viewer"}), 200, "member")
	viewer := str(c.want(c.do("POST", "/v1/auth/login", "", map[string]any{"tenant": "acme", "email": "v@example.com", "password": "user-password-1"}), 200, "login"), "token")
	cred := str(c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "hook token", "type": "httpHeader",
		"data": map[string]any{"name": "X-Token", "value": "tok-123456"}}), 201, "credential"), "id")

	create := func(definition string) string {
		t.Helper()
		wid := str(c.want(c.do("POST", "/v1/projects/"+pid+"/workflows", owner, map[string]any{"definition": def(t, definition)}), 201, "create"), "id")
		c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", owner, map[string]any{}), 201, "publish")
		return wid
	}
	ordersURL := base + "/v1/hooks/acme/orders"
	auth := map[string]string{"X-Token": "tok-123456", "Content-Type": "application/json"}

	// Published but inactive: no webhook.
	wf1 := create(fmt.Sprintf(hookWorkflow, cred))
	if s, _, _ := c.hookRaw("POST", ordersURL, auth, `{"qty":3}`); s != 404 {
		t.Fatalf("inactive webhook: %d", s)
	}
	c.want(c.do("POST", "/v1/workflows/"+wf1+"/activate", viewer, nil), 403, "viewer cannot activate")
	act := c.want(c.do("POST", "/v1/workflows/"+wf1+"/activate", owner, nil), 200, "activate")
	trig, _ := act.body["triggers"].([]any)
	if act.body["active"] != true || len(trig) != 1 || trig[0].(map[string]any)["url"] != "http://localhost:8080/v1/hooks/acme/orders" {
		t.Fatalf("activate = %v", act.body)
	}
	if w := c.want(c.do("GET", "/v1/workflows/"+wf1, viewer, nil), 200, "get"); w.body["active"] != true {
		t.Errorf("workflow not active: %v", w.body)
	}

	// Authentication, method, tenant.
	for name, h := range map[string]map[string]string{"missing": {"Content-Type": "application/json"}, "wrong": {"X-Token": "nope"}} {
		if s, _, _ := c.hookRaw("POST", ordersURL, h, `{"qty":3}`); s != 401 {
			t.Errorf("%s token: %d", name, s)
		}
	}
	if s, _, _ := c.hookRaw("GET", ordersURL, auth, ""); s != 404 {
		t.Errorf("wrong method: %d", s)
	}
	if s, _, _ := c.hookRaw("POST", base+"/v1/hooks/globex/orders", auth, `{"qty":3}`); s != 404 {
		t.Errorf("other tenant: %d", s)
	}
	if s, _, _ := c.hookRaw("POST", ordersURL, auth, `{"qty":"`+strings.Repeat("x", 3000)+`"}`); s != 413 {
		t.Errorf("body limit: %d", s)
	}

	// responseNode: the Respond node's answer.
	s, h, body := c.hookRaw("POST", ordersURL, auth, `{"qty":3}`)
	if s != 201 || h.Get("X-Kind") != "order" || h.Get("Content-Type") != "application/json" || body != `{"qty":3,"total":6}` {
		t.Fatalf("respond: %d %v %s", s, h, body)
	}
	exec := c.waitExecution(owner, h.Get("X-Cocon-Execution-Id"))
	if str(exec, "mode") != "webhook" || str(exec, "status") != "succeeded" {
		t.Fatalf("execution = %v", exec.body)
	}
	in := c.want(c.do("GET", "/v1/executions/"+h.Get("X-Cocon-Execution-Id")+"/node-runs/in", owner, nil), 200, "trigger run")
	raw, _ := json.Marshal(in.body)
	if strings.Contains(string(raw), "tok-123456") || !strings.Contains(string(raw), `"content-type":"application/json"`) {
		t.Errorf("trigger item must keep headers but not the token: %s", raw)
	}

	// A second workflow may not take the same route while wf1 is active.
	wf3 := create(`{"schemaVersion":2,"name":"failing","nodes":[
	 {"id":"in","name":"In","type":"core.webhookTrigger@1","params":{"path":"orders","responseMode":"lastNode"},"settings":{}},
	 {"id":"boom","name":"Boom","type":"core.stopAndError@1","params":{"message":"no"},"settings":{}}],
	 "connections":[{"from":"in","fromPort":"main","to":"boom","toPort":"main"}]}`)
	if r := c.want(c.do("POST", "/v1/workflows/"+wf3+"/activate", owner, nil), 409, "route taken"); str(r, "code") != "trigger_conflict" {
		t.Errorf("conflict = %v", r.body)
	}
	c.want(c.do("POST", "/v1/workflows/"+wf1+"/deactivate", owner, nil), 200, "deactivate")
	if s, _, _ := c.hookRaw("POST", ordersURL, auth, `{"qty":3}`); s != 404 {
		t.Errorf("deactivated webhook: %d", s)
	}
	c.want(c.do("POST", "/v1/workflows/"+wf3+"/activate", owner, nil), 200, "route free again")
	s, _, body = c.hookRaw("POST", ordersURL, nil, "")
	if s != 500 || !strings.Contains(body, `"status":"failed"`) || strings.Contains(body, "error") {
		t.Errorf("failed execution: %d %s", s, body)
	}

	// Generated path, lastNode with all items, then republished as
	// immediately with dedup and a rate limit: the URL stays.
	wf2 := create(fmt.Sprintf(echoWorkflow, `"responseMode":"lastNode","responseData":"allItems"`))
	w2 := c.want(c.do("GET", "/v1/workflows/"+wf2, owner, nil), 200, "get")
	if !strings.Contains(fmt.Sprint(w2.body["issues"]), "webhook_no_auth") {
		t.Errorf("missing no-auth warning: %v", w2.body["issues"])
	}
	act = c.want(c.do("POST", "/v1/workflows/"+wf2+"/activate", owner, nil), 200, "activate")
	echoURL := strings.Replace(act.body["triggers"].([]any)[0].(map[string]any)["url"].(string), "http://localhost:8080", base, 1)
	if len(echoURL) < len(base)+len("/v1/hooks/acme/")+32 {
		t.Fatalf("generated url %s", echoURL)
	}
	if s, _, body := c.hookRaw("POST", echoURL+"?n=7", nil, ""); s != 200 || body != `[{"seen":"7"}]`+"\n" {
		t.Fatalf("lastNode: %d %q", s, body)
	}
	v1 := str(c.want(c.do("GET", "/v1/workflows/"+wf2, owner, nil), 200, "get"), "publishedVersionId")
	c.want(c.do("PUT", "/v1/workflows/"+wf2+"/draft", owner, map[string]any{"baseRevision": 1,
		"definition": def(t, fmt.Sprintf(echoWorkflow, `"dedupHeader":"X-Delivery","rateLimitPerMinute":3`))}), 200, "draft")
	c.want(c.do("POST", "/v1/workflows/"+wf2+"/publish", owner, map[string]any{}), 201, "publish v2")
	s, _, body = c.hookRaw("POST", echoURL, map[string]string{"X-Delivery": "d1"}, "")
	var first map[string]any
	_ = json.Unmarshal([]byte(body), &first)
	if s != 202 || first["executionId"] == nil {
		t.Fatalf("immediately: %d %s", s, body)
	}
	s, _, body = c.hookRaw("POST", echoURL, map[string]string{"X-Delivery": "d1"}, "")
	var dup map[string]any
	_ = json.Unmarshal([]byte(body), &dup)
	if s != 200 || dup["duplicate"] != true || dup["executionId"] != first["executionId"] {
		t.Errorf("duplicate: %d %s", s, body)
	}
	if s, _, _ := c.hookRaw("POST", echoURL, map[string]string{"X-Delivery": "d2"}, ""); s != 202 {
		t.Errorf("new delivery: %d", s)
	}
	if s, h, _ := c.hookRaw("POST", echoURL, map[string]string{"X-Delivery": "d3"}, ""); s != 429 || h.Get("Retry-After") == "" {
		t.Errorf("rate limit: %d %v", s, h)
	}
	execs := itemsOf(c.want(c.do("GET", "/v1/workflows/"+wf2+"/executions", owner, nil), 200, "executions"))
	if len(execs) != 3 { // lastNode call, d1, d2
		t.Errorf("executions = %d, want 3", len(execs))
	}

	// Rollback takes effect for the next request. v1 has the default rate
	// limit (600/min), so the bucket refills within a fraction of a second.
	c.want(c.do("POST", "/v1/workflows/"+wf2+"/rollback", owner, map[string]any{"versionId": v1}), 200, "rollback")
	time.Sleep(200 * time.Millisecond)
	if s, _, body := c.hookRaw("POST", echoURL+"?n=8", nil, ""); s != 200 || body != `[{"seen":"8"}]`+"\n" {
		t.Errorf("after rollback: %d %q", s, body)
	}

	// No answer within the response timeout: 202 with the execution id.
	slow := create(`{"schemaVersion":2,"name":"slow","nodes":[
	 {"id":"in","name":"In","type":"core.webhookTrigger@1","params":{"path":"slow/answer","responseMode":"responseNode"},"settings":{}},
	 {"id":"wait","name":"Wait","type":"core.wait@1","params":{"seconds":2},"settings":{}},
	 {"id":"answer","name":"Answer","type":"core.respondToWebhook@1","settings":{}}],
	 "connections":[{"from":"in","fromPort":"main","to":"wait","toPort":"main"},{"from":"wait","fromPort":"main","to":"answer","toPort":"main"}]}`)
	c.want(c.do("POST", "/v1/workflows/"+slow+"/activate", owner, nil), 200, "activate slow")
	if s, _, body := c.hookRaw("POST", base+"/v1/hooks/acme/slow/answer", nil, ""); s != 202 || !strings.Contains(body, "executionId") {
		t.Errorf("timeout: %d %s", s, body)
	}

	// Tenants are separate: globex cannot see acme's workflow.
	c.want(c.do("POST", "/v1/workflows/"+wf2+"/deactivate", other, nil), 404, "other tenant")
}
