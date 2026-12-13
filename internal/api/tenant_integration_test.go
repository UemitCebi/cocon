package api_test

import (
	"context"
	"testing"
	"time"

	"cocon.xebi.io/internal/store/storetest"
)

const prunedWorkflow = `{"schemaVersion":2,"name":"pruned","settings":{"saveData":"none"},"nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"s","name":"Set","type":"core.set@1","params":{"fields":{"x":"y"}},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"s","toPort":"main"}]}`

// TestRetentionAPI: the tenant's retention policy is read by members and
// changed by owners; pruned executions say so and cannot be retried.
func TestRetentionAPI(t *testing.T) {
	st := storetest.Setup(t)
	c, svc := newServer(t, st)
	ctx := context.Background()
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c.want(c.do("POST", "/v1/users", owner, map[string]any{"email": "m@example.com", "password": "user-password-1"}), 201, "user")
	member := str(c.want(c.do("POST", "/v1/auth/login", "", map[string]any{"tenant": "acme", "email": "m@example.com", "password": "user-password-1"}), 200, "login"), "token")

	retention := func(r resp) map[string]any { m, _ := r.body["retention"].(map[string]any); return m }
	got := retention(c.want(c.do("GET", "/v1/tenant", member, nil), 200, "get"))
	if got["dataRetentionDays"] != 30.0 || got["executionRetentionDays"] != 90.0 {
		t.Errorf("defaults %v", got)
	}
	c.want(c.do("PATCH", "/v1/tenant", member, map[string]any{"dataRetentionDays": 7}), 403, "member")
	got = retention(c.want(c.do("PATCH", "/v1/tenant", owner, map[string]any{"dataRetentionDays": 7}), 200, "patch"))
	if got["dataRetentionDays"] != 7.0 || got["executionRetentionDays"] != 90.0 {
		t.Errorf("after patch %v", got)
	}
	got = retention(c.want(c.do("PATCH", "/v1/tenant", owner, map[string]any{"executionRetentionDays": nil}), 200, "null"))
	if got["dataRetentionDays"] != 7.0 || got["executionRetentionDays"] != nil {
		t.Errorf("after null %v", got)
	}
	c.want(c.do("PATCH", "/v1/tenant", owner, map[string]any{"dataRetentionDays": 0}), 400, "zero")
	c.want(c.do("PATCH", "/v1/tenant", owner, map[string]any{"dataRetentionDays": "7"}), 400, "string")
	c.want(c.do("PATCH", "/v1/tenant", owner, map[string]any{"keep": 1}), 400, "unknown field")

	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Ops"}), 201, "project"), "id")
	wid := str(c.want(c.do("POST", "/v1/projects/"+pid+"/workflows", owner, map[string]any{"definition": def(t, prunedWorkflow)}), 201, "create"), "id")
	c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", owner, map[string]any{}), 201, "publish")
	id := str(c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", owner, map[string]any{}), 202, "start"), "executionId")
	if ex := c.waitExecution(owner, id); str(ex, "status") != "succeeded" {
		t.Fatalf("status %v", ex.body)
	}
	if nr := c.want(c.do("GET", "/v1/executions/"+id+"/node-runs/s", owner, nil), 200, "node run"); nr.body["pruned"] != nil {
		t.Errorf("pruned before the job: %v", nr.body)
	}
	if n, err := st.PruneData(ctx, 0, 100); err != nil || n != 1 {
		t.Fatalf("prune: %d %v", n, err)
	}
	if ex := c.want(c.do("GET", "/v1/executions/"+id, owner, nil), 200, "execution"); ex.body["dataPrunedAt"] == nil {
		t.Errorf("execution %v", ex.body)
	}
	nr := c.want(c.do("GET", "/v1/executions/"+id+"/node-runs/s", owner, nil), 200, "node run")
	if outs, _ := nr.body["outputs"].(map[string]any); nr.body["pruned"] != true || len(outs) != 0 {
		t.Errorf("node run %v", nr.body)
	}
	c.want(c.do("POST", "/v1/executions/"+id+"/retry", owner, map[string]any{"fromNodeId": "s"}), 409, "retry pruned")
}
