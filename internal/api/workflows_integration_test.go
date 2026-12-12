package api_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/store/storetest"
)

const wfV1 = `{"schemaVersion":2,"name":"vat","settings":{"vars":{"rate":0.19}},"nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"calc","name":"Calc","type":"core.code@1","params":{"code":"return items.map(i => ({ json: { ...i.json, gross: Math.round(i.json.net * (1 + $vars.rate) * 100) / 100 } }));"},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"calc","toPort":"main"}]}`

func def(t *testing.T, s string) json.RawMessage {
	t.Helper()
	if !json.Valid([]byte(s)) {
		t.Fatalf("invalid test JSON: %s", s)
	}
	return json.RawMessage(s)
}

// waitExecution polls the API until the execution has finished.
func (c client) waitExecution(token, id string) resp {
	c.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		r := c.want(c.do("GET", "/v1/executions/"+id, token, nil), 200, "get execution")
		if s := str(r, "status"); s != "running" {
			return r // finished, or waiting durably
		}
		time.Sleep(50 * time.Millisecond)
	}
	c.t.Fatalf("execution %s did not finish", id)
	return resp{}
}

func TestWorkflowsExecutionsCredentials(t *testing.T) {
	st := storetest.Setup(t)
	c, svc := newServer(t, st)
	ctx := context.Background()

	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Billing"}), 201, "project"), "id")
	member := func(email, role string) string {
		u := c.want(c.do("POST", "/v1/users", owner, map[string]any{"email": email, "password": "user-password-1"}), 201, "user "+email)
		if role != "" {
			c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+str(u, "id"), owner, map[string]any{"role": role}), 200, "member "+email)
		}
		return str(c.want(c.do("POST", "/v1/auth/login", "", map[string]any{"tenant": "acme", "email": email, "password": "user-password-1"}), 200, "login "+email), "token")
	}
	editor, runnerTok, viewer, outsider := member("ed@example.com", "editor"), member("run@example.com", "runner"), member("view@example.com", "viewer"), member("out@example.com", "")

	// Create.
	c.want(c.do("POST", "/v1/projects/"+pid+"/workflows", viewer, map[string]any{"definition": def(t, wfV1)}), 403, "viewer cannot create")
	c.want(c.do("POST", "/v1/projects/"+pid+"/workflows", outsider, map[string]any{"definition": def(t, wfV1)}), 404, "outsider")
	c.want(c.do("POST", "/v1/projects/"+pid+"/workflows", editor, map[string]any{"definition": def(t, `{"schemaVersion":2,"nope":1}`)}), 400, "malformed definition")
	wf := c.want(c.do("POST", "/v1/projects/"+pid+"/workflows", editor, map[string]any{"definition": def(t, wfV1)}), 201, "create")
	wid := str(wf, "id")
	if wf.body["draftRevision"] != 1.0 || wf.body["publishedVersionId"] != nil || str(wf, "name") != "vat" || wf.body["issues"] != nil {
		t.Fatalf("created %v", wf.body)
	}
	if ws := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/workflows", viewer, nil), 200, "list")); len(ws) != 1 || ws[0]["draft"] != nil {
		t.Fatalf("list %v", ws)
	}
	c.want(c.do("GET", "/v1/workflows/"+wid, outsider, nil), 404, "outsider get")

	// Not yet published.
	c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", runnerTok, map[string]any{}), 400, "unpublished")

	// Drafts: optimistic concurrency and invalid drafts.
	broken := strings.Replace(wfV1, "core.code@1", "core.nope@1", 1)
	c.want(c.do("PUT", "/v1/workflows/"+wid+"/draft", editor, map[string]any{"definition": def(t, broken), "baseRevision": 0}), 409, "stale revision")
	c.want(c.do("PUT", "/v1/workflows/"+wid+"/draft", editor, map[string]any{"definition": def(t, broken)}), 400, "baseRevision required")
	c.want(c.do("PUT", "/v1/workflows/"+wid+"/draft", runnerTok, map[string]any{"definition": def(t, broken), "baseRevision": 1}), 403, "runner cannot edit")
	d := c.want(c.do("PUT", "/v1/workflows/"+wid+"/draft", editor, map[string]any{"definition": def(t, broken), "baseRevision": 1}), 200, "save broken draft")
	if d.body["draftRevision"] != 2.0 || !strings.Contains(fmtJSON(d.body["issues"]), "unknown_type") {
		t.Fatalf("broken draft %v", d.body)
	}
	r := c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", editor, map[string]any{}), 422, "publish broken")
	if str(r, "code") != "invalid_workflow" || !strings.Contains(fmtJSON(r.body["issues"]), "nodes[1].type") {
		t.Fatalf("422 body %v", r.body)
	}
	c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", editor, map[string]any{"version": "draft"}), 422, "run broken draft")
	c.want(c.do("PUT", "/v1/workflows/"+wid+"/draft", editor, map[string]any{"definition": def(t, wfV1), "baseRevision": 2}), 200, "fix draft")

	// Publish.
	c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", runnerTok, map[string]any{}), 403, "runner cannot publish")
	c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", editor, map[string]any{"baseRevision": 1}), 409, "publish stale revision")
	p1 := c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", editor, map[string]any{"message": "first"}), 201, "publish")
	v1 := str(p1, "versionId")
	if p := c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", editor, map[string]any{}), 200, "publish unchanged"); p.body["changed"] != false || str(p, "versionId") != v1 {
		t.Fatalf("republish %v", p.body)
	}

	// Run the published version.
	c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", viewer, map[string]any{}), 403, "viewer cannot run")
	c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", runnerTok, map[string]any{"input": 42}), 400, "bad input")
	start := c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", runnerTok, map[string]any{"input": []any{map[string]any{"net": 100, "id": json.Number("9007199254740993")}}}), 202, "start")
	if str(start, "versionId") != v1 || !strings.HasPrefix(start.header.Get("Location"), "/v1/executions/") {
		t.Fatalf("start %v %v", start.body, start.header)
	}
	ex := c.waitExecution(viewer, str(start, "executionId"))
	if str(ex, "status") != "succeeded" || len(ex.body["nodeRuns"].([]any)) != 2 {
		t.Fatalf("execution %v", ex.body)
	}
	nr := c.want(c.do("GET", "/v1/executions/"+str(start, "executionId")+"/node-runs/calc", viewer, nil), 200, "node run")
	if out := fmtJSON(nr.body["outputs"]); !strings.Contains(out, `"gross":119`) {
		t.Errorf("outputs %s", out)
	}
	if in := nr.body["inputs"].([]any); len(in) != 1 || in[0].(map[string]any)["fromNode"] != "t" {
		t.Errorf("calc inputs %v", nr.body["inputs"])
	}
	if s := fmtJSON(nr.body["schemas"]); !strings.Contains(s, `"gross"`) || !strings.Contains(s, `"integer"`) {
		t.Errorf("calc schemas %s", s)
	}

	// Latest inferred schemas per node and port.
	c.want(c.do("GET", "/v1/workflows/"+wid+"/schemas", outsider, nil), 404, "outsider schemas")
	ports := map[string]map[string]any{}
	for _, ps := range itemsOf(c.want(c.do("GET", "/v1/workflows/"+wid+"/schemas?version=published", viewer, nil), 200, "schemas")) {
		ports[ps["nodeId"].(string)+"."+ps["port"].(string)] = ps
	}
	if ports["t.main"] == nil || ports["calc.main"] == nil || ports["calc.main"]["executionId"] != str(start, "executionId") {
		t.Errorf("schemas %v", ports)
	}

	raw := c.raw("GET", "/v1/executions/"+str(start, "executionId")+"/node-runs/t", viewer)
	if !strings.Contains(raw, "9007199254740993") {
		t.Errorf("large IDs must survive the API exactly: %s", raw)
	}
	c.want(c.do("GET", "/v1/executions/"+str(start, "executionId")+"/node-runs/nope", viewer, nil), 404, "unknown node")
	c.want(c.do("GET", "/v1/executions/"+str(start, "executionId"), outsider, nil), 404, "outsider execution")

	// Retry from a node: a new linked execution reuses the trigger run.
	exID := str(start, "executionId")
	c.want(c.do("POST", "/v1/executions/"+exID+"/retry", viewer, map[string]any{"fromNodeId": "calc"}), 403, "viewer cannot retry")
	c.want(c.do("POST", "/v1/executions/"+exID+"/retry", outsider, map[string]any{"fromNodeId": "calc"}), 404, "outsider retry")
	c.want(c.do("POST", "/v1/executions/"+exID+"/retry", runnerTok, map[string]any{}), 400, "fromNodeId required")
	c.want(c.do("POST", "/v1/executions/"+exID+"/retry", runnerTok, map[string]any{"fromNodeId": "t"}), 400, "retry from trigger")
	c.want(c.do("POST", "/v1/executions/"+exID+"/retry", runnerTok, map[string]any{"fromNodeId": "nope"}), 400, "retry from unknown node")
	rt := c.want(c.do("POST", "/v1/executions/"+exID+"/retry", runnerTok, map[string]any{"fromNodeId": "calc"}), 202, "retry")
	if str(rt, "retryOf") != exID || str(rt, "versionId") != v1 || rt.header.Get("Location") != "/v1/executions/"+str(rt, "executionId") {
		t.Fatalf("retry %v %v", rt.body, rt.header)
	}
	rex := c.waitExecution(viewer, str(rt, "executionId"))
	if str(rex, "status") != "succeeded" || str(rex, "mode") != "retry" || str(rex, "retryOf") != exID {
		t.Fatalf("retry execution %v", rex.body)
	}
	for _, r := range rex.body["nodeRuns"].([]any) {
		run := r.(map[string]any)
		if reused := run["reused"] == true; reused != (run["nodeId"] == "t") {
			t.Errorf("node run %v: reused = %v", run["nodeId"], reused)
		}
	}
	if nr := c.want(c.do("GET", "/v1/executions/"+str(rt, "executionId")+"/node-runs/calc", viewer, nil), 200, "retried node run"); !strings.Contains(fmtJSON(nr.body["outputs"]), `"gross":119`) {
		t.Errorf("retried outputs %v", nr.body["outputs"])
	}

	// Draft run, then publishing that content promotes the snapshot.
	v2def := strings.Replace(wfV1, `"rate":0.19`, `"rate":0.07`, 1)
	c.want(c.do("PUT", "/v1/workflows/"+wid+"/draft", editor, map[string]any{"definition": def(t, v2def), "baseRevision": 3}), 200, "draft v2")
	dr := c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", editor, map[string]any{"version": "draft", "input": map[string]any{"net": 100}}), 202, "draft run")
	v2 := str(dr, "versionId")
	if v2 == v1 {
		t.Fatal("draft run used the published version")
	}
	c.waitExecution(editor, str(dr, "executionId"))
	kinds := map[string]string{}
	for _, v := range itemsOf(c.want(c.do("GET", "/v1/workflows/"+wid+"/versions", viewer, nil), 200, "versions")) {
		kinds[v["id"].(string)] = v["kind"].(string)
	}
	if kinds[v1] != "published" || kinds[v2] != "draft_snapshot" {
		t.Fatalf("versions %v", kinds)
	}
	c.want(c.do("POST", "/v1/workflows/"+wid+"/rollback", editor, map[string]any{"versionId": v2}), 400, "rollback to a snapshot")
	if p := c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", editor, map[string]any{"message": "lower rate"}), 201, "publish v2"); str(p, "versionId") != v2 {
		t.Fatalf("publish v2 %v", p.body)
	}
	v := c.want(c.do("GET", "/v1/workflows/"+wid+"/versions/"+v2, viewer, nil), 200, "get v2")
	if str(v, "kind") != "published" || str(v, "parentId") != v1 || str(v, "message") != "lower rate" || v.body["definition"] == nil {
		t.Fatalf("v2 %v", v.body)
	}

	// Rollback.
	c.want(c.do("POST", "/v1/workflows/"+wid+"/rollback", editor, map[string]any{"versionId": v1}), 200, "rollback")
	if w := c.want(c.do("GET", "/v1/workflows/"+wid, viewer, nil), 200, "get"); str(w, "publishedVersionId") != v1 {
		t.Fatalf("after rollback %v", w.body)
	}
	var actions []string
	for _, p := range itemsOf(c.want(c.do("GET", "/v1/workflows/"+wid+"/publications", viewer, nil), 200, "publications")) {
		actions = append(actions, p["action"].(string))
	}
	if strings.Join(actions, ",") != "rollback,publish,publish" {
		t.Fatalf("publications %v", actions)
	}

	// Listing with pagination and filter.
	page := c.want(c.do("GET", "/v1/workflows/"+wid+"/executions?limit=1", viewer, nil), 200, "page 1")
	if len(itemsOf(page)) != 1 || page.body["nextCursor"] == nil {
		t.Fatalf("page 1 %v", page.body)
	}
	page2 := c.want(c.do("GET", "/v1/workflows/"+wid+"/executions?limit=5&cursor="+str(page, "nextCursor"), viewer, nil), 200, "page 2")
	if len(itemsOf(page2)) != 2 || page2.body["nextCursor"] != nil { // manual run + its retry
		t.Fatalf("page 2 %v", page2.body)
	}
	if n := len(itemsOf(c.want(c.do("GET", "/v1/workflows/"+wid+"/executions?status=failed", viewer, nil), 200, "filter"))); n != 0 {
		t.Errorf("failed executions %d", n)
	}
	c.want(c.do("GET", "/v1/workflows/"+wid+"/executions?status=weird", viewer, nil), 400, "bad status")

	// Cancel.
	slow := `{"schemaVersion":2,"name":"slow","settings":{},"nodes":[{"id":"t","name":"t","type":"core.manualTrigger@1","settings":{}},{"id":"w","name":"w","type":"core.wait@1","params":{"seconds":30},"settings":{}}],"connections":[{"from":"t","fromPort":"main","to":"w","toPort":"main"}]}`
	sid := str(c.want(c.do("POST", "/v1/projects/"+pid+"/workflows", editor, map[string]any{"definition": def(t, slow)}), 201, "slow"), "id")
	sx := str(c.want(c.do("POST", "/v1/workflows/"+sid+"/executions", runnerTok, map[string]any{"version": "draft"}), 202, "start slow"), "executionId")
	c.want(c.do("POST", "/v1/executions/"+sx+"/cancel", viewer, nil), 403, "viewer cannot cancel")
	c.want(c.do("POST", "/v1/executions/"+sx+"/cancel", runnerTok, nil), 202, "cancel")
	if e := c.waitExecution(runnerTok, sx); str(e, "status") != "cancelled" {
		t.Fatalf("cancelled %v", e.body)
	}
	c.want(c.do("POST", "/v1/executions/"+sx+"/cancel", runnerTok, nil), 409, "cancel finished")

	// Credentials.
	if ts := itemsOf(c.want(c.do("GET", "/v1/credential-types", viewer, nil), 200, "types")); len(ts) == 0 {
		t.Fatal("no credential types")
	}
	if ns := itemsOf(c.want(c.do("GET", "/v1/node-types", viewer, nil), 200, "node types")); len(ns) < 10 {
		t.Fatalf("node types %d", len(ns))
	}
	c.want(c.do("GET", "/v1/projects/"+pid+"/credentials", viewer, nil), 403, "viewer cannot list credentials")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", runnerTok, map[string]any{"name": "api", "type": "httpBearer", "data": map[string]any{"token": "s3cret-value"}}), 403, "runner cannot create")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", editor, map[string]any{"name": "api", "type": "httpBearer", "data": map[string]any{}}), 400, "missing field")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", editor, map[string]any{"name": "api", "type": "nope", "data": map[string]any{}}), 400, "unknown type")
	cr := c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", editor, map[string]any{"name": "api", "type": "httpBearer", "data": map[string]any{"token": "s3cret-value"}}), 201, "create credential")
	if strings.Contains(fmtJSON(cr.body), "s3cret") {
		t.Fatal("secret returned")
	}
	cid := str(cr, "id")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", editor, map[string]any{"name": "api", "type": "httpBearer", "data": map[string]any{"token": "x"}}), 409, "duplicate name")
	c.want(c.do("GET", "/v1/projects/"+pid+"/credentials", runnerTok, nil), 403, "runner cannot list credentials")
	if cs := c.raw("GET", "/v1/projects/"+pid+"/credentials", editor); strings.Contains(cs, "s3cret") || !strings.Contains(cs, `"api"`) {
		t.Fatalf("list %s", cs)
	}
	if u := c.want(c.do("PATCH", "/v1/credentials/"+cid, editor, map[string]any{"name": "api2", "data": map[string]any{"token": "new-secret"}}), 200, "update"); str(u, "name") != "api2" {
		t.Fatalf("update %v", u.body)
	}
	c.want(c.do("PATCH", "/v1/credentials/"+cid, outsider, map[string]any{"name": "x"}), 404, "outsider credential")
	c.want(c.do("DELETE", "/v1/credentials/"+cid, runnerTok, nil), 403, "runner cannot delete")
	c.want(c.do("DELETE", "/v1/credentials/"+cid, editor, nil), 204, "delete")
	c.want(c.do("DELETE", "/v1/credentials/"+cid, editor, nil), 404, "deleted")

	// Another tenant sees nothing.
	_, _, other, err := svc.Bootstrap(ctx, "other", "Other", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c.want(c.do("GET", "/v1/workflows/"+wid, other, nil), 404, "other tenant workflow")
	c.want(c.do("GET", "/v1/executions/"+str(start, "executionId"), other, nil), 404, "other tenant execution")
}

func fmtJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
