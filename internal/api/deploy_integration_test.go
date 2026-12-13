package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/deploy"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/workflow"
)

const deployMain = `{"schemaVersion":2,"name":"Main","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"h","name":"Fetch","type":"http.request@1","params":{"url":"https://example.com"},"credentials":{"auth":{"name":"crm"}},"settings":{}},
 {"id":"x","name":"Child","type":"core.executeWorkflow@1","params":{"workflowId":"key:jobs/child"},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"h","toPort":"main"},{"from":"h","fromPort":"main","to":"x","toPort":"main"}]}`

const deployChild = `{"schemaVersion":2,"name":"Child","nodes":[{"id":"t","name":"Called","type":"core.workflowTrigger@1","settings":{}}],"connections":[]}`

const deployTick = `{"schemaVersion":2,"name":"Tick","nodes":[
 {"id":"tick","name":"Tick","type":"core.scheduleTrigger@1","params":{"cron":"0 3 * * *"},"settings":{}},
 {"id":"n","name":"Next","type":"core.noop@1","settings":{}}],
 "connections":[{"from":"tick","fromPort":"main","to":"n","toPort":"main"}]}`

func bundle(t *testing.T, kv ...string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for i := 0; i < len(kv); i += 2 {
		out = append(out, map[string]any{"key": kv[i], "definition": def(t, kv[i+1])})
	}
	return out
}

func entries(r resp) map[string]map[string]any {
	out := map[string]map[string]any{}
	plan := r.body
	if p, ok := r.body["plan"].(map[string]any); ok {
		plan = p
	}
	xs, _ := plan["workflows"].([]any)
	for _, x := range xs {
		e := x.(map[string]any)
		out[e["key"].(string)] = e
	}
	return out
}

func TestDeploy(t *testing.T) {
	st := storetest.Setup(t)
	c, svc := newServerWith(t, st, registry.New().Register(core.All()...).Register(httpnode.New(http.DefaultClient)).
		RegisterCredentialTypes(httpnode.CredentialTypes()...))
	ctx := context.Background()
	tenant, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Billing"}), 201, "project"), "id")
	cred := str(c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "crm", "type": "httpBearer",
		"data": map[string]any{"token": "t0k3n"}}), 201, "credential"), "id")
	u := c.want(c.do("POST", "/v1/users", owner, map[string]any{"email": "run@example.com", "password": "user-password-1"}), 201, "user")
	c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+str(u, "id"), owner, map[string]any{"role": "runner"}), 200, "member")
	runnerTok := str(c.want(c.do("POST", "/v1/auth/login", "", map[string]any{"tenant": "acme", "email": "run@example.com", "password": "user-password-1"}), 200, "login"), "token")
	path := "/v1/projects/" + pid + "/deploy"
	wfs := bundle(t, "app/main", deployMain, "jobs/child", deployChild)

	c.want(c.do("POST", path, runnerTok, map[string]any{"workflows": wfs}), 403, "runner cannot deploy")

	// Plan (dry run) changes nothing.
	plan := entries(c.want(c.do("POST", path, owner, map[string]any{"workflows": wfs, "publish": true, "dryRun": true}), 200, "plan"))
	if plan["app/main"]["draft"] != "create" || plan["jobs/child"]["publish"] != "publish" {
		t.Fatalf("plan %v", plan)
	}
	if ws := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/workflows", owner, nil), 200, "list")); len(ws) != 0 {
		t.Fatalf("dry run created %v", ws)
	}

	// Deploy and publish: references are resolved in the stored versions.
	r := c.want(c.do("POST", path, owner, map[string]any{"workflows": wfs, "publish": true, "message": "first"}), 200, "deploy")
	if r.body["applied"] != true {
		t.Fatalf("not applied: %v", r.body)
	}
	got := entries(r)
	mainID, childID := got["app/main"]["workflowId"].(string), got["jobs/child"]["workflowId"].(string)
	wf := c.want(c.do("GET", "/v1/workflows/"+mainID, owner, nil), 200, "main")
	draft := jsonStr(t, wf.body["draft"])
	if !strings.Contains(draft, cred) || !strings.Contains(draft, childID) || strings.Contains(draft, "key:") || str(wf, "key") != "app/main" ||
		wf.body["publishedVersionId"] != got["app/main"]["versionId"] {
		t.Fatalf("stored main %v", wf.body)
	}

	// Redeploying the same files changes nothing; a rename changes the
	// draft but not the published content.
	if r := c.want(c.do("POST", path, owner, map[string]any{"workflows": wfs, "publish": true}), 200, "redeploy"); r.body["applied"] != false {
		t.Errorf("redeploy applied: %v", r.body)
	}
	renamed := bundle(t, "app/main", strings.Replace(deployMain, `"name":"Main"`, `"name":"Main v2"`, 1), "jobs/child", deployChild)
	got = entries(c.want(c.do("POST", path, owner, map[string]any{"workflows": renamed, "publish": true}), 200, "rename"))
	if got["app/main"]["draft"] != "update" || got["app/main"]["publish"] != "unchanged" || got["jobs/child"]["draft"] != "unchanged" {
		t.Errorf("rename plan %v", got)
	}

	// Invalid: an unknown credential name; nothing is applied.
	bad := bundle(t, "app/main", strings.Replace(deployMain, `"name":"crm"`, `"name":"nope"`, 1), "jobs/new", deployChild)
	r = c.want(c.do("POST", path, owner, map[string]any{"workflows": bad}), 422, "unknown credential")
	if issues := entries(r)["app/main"]["issues"]; issues == nil || !strings.Contains(jsonStr(t, issues), `no credential named \"nope\"`) {
		t.Errorf("issues %v", issues)
	}
	if ws := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/workflows", owner, nil), 200, "list")); len(ws) != 2 {
		t.Errorf("invalid deploy created workflows: %d", len(ws))
	}
	c.want(c.do("POST", path, owner, map[string]any{"workflows": bundle(t, "Bad Key", deployChild)}), 400, "bad key")

	// Activation with publish registers the schedule; unmanaged keys are reported.
	r = c.want(c.do("POST", path, owner, map[string]any{"workflows": bundle(t, "jobs/tick", deployTick), "publish": true,
		"activation": map[string]bool{"jobs/tick": true}}), 200, "activate")
	tick := entries(r)["jobs/tick"]
	if tick["activation"] != "activate" || !strings.Contains(jsonStr(t, r.body["unmanaged"]), "app/main") {
		t.Fatalf("activate %v", r.body)
	}
	if w := c.want(c.do("GET", "/v1/workflows/"+tick["workflowId"].(string), owner, nil), 200, "tick"); w.body["active"] != true {
		t.Errorf("not active: %v", w.body)
	}
	r = c.want(c.do("POST", path, owner, map[string]any{"workflows": bundle(t, "jobs/tick", deployTick), "activation": map[string]bool{"jobs/tick": false}}), 200, "deactivate")
	if entries(r)["jobs/tick"]["activation"] != "deactivate" {
		t.Errorf("deactivate %v", r.body)
	}

	// A plan applied after the project changed is refused as a whole.
	tid := tenant
	cur, creds, err := st.DeployState(ctx, tid, uuid.MustParse(pid))
	if err != nil {
		t.Fatal(err)
	}
	p, err := deploy.MakePlan(deploy.Request{Workflows: []deploy.Item{{Key: "app/main", Definition: json.RawMessage(deployMain)}, {Key: "jobs/other", Definition: json.RawMessage(deployChild)}}},
		cur, creds, func(*workflow.Definition) workflow.Issues { return nil })
	if err != nil {
		t.Fatal(err)
	}
	c.want(c.do("PUT", "/v1/workflows/"+mainID+"/draft", owner, map[string]any{"definition": def(t, draft), "baseRevision": 2}), 200, "concurrent edit")
	steps := []store.DeployStep{{Entry: p.Entries[1]}, {Entry: p.Entries[0]}}
	if err := st.ApplyDeploy(ctx, tid, uuid.MustParse(pid), steps, "", uuid.Nil); !errors.Is(err, store.ErrDeployConflict) {
		t.Fatalf("stale apply: %v", err)
	}
	if ws := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/workflows", owner, nil), 200, "list")); len(ws) != 3 {
		t.Errorf("partial apply: %d workflows", len(ws))
	}

	// Export: source form with names and keys; workflows without a key get
	// a suggestion, which can be set.
	manual := str(c.want(c.do("POST", "/v1/projects/"+pid+"/workflows", owner, map[string]any{"definition": def(t, strings.Replace(deployChild, `"Child"`, `"Jobs Child"`, 1))}), 201, "create"), "id")
	ex := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/export", owner, nil), 200, "export"))
	byID := map[string]map[string]any{}
	for _, e := range ex {
		byID[e["workflowId"].(string)] = e
	}
	if d := jsonStr(t, byID[mainID]["definition"]); !strings.Contains(d, `"name":"crm"`) || !strings.Contains(d, `"key:jobs/child"`) || strings.Contains(d, cred) {
		t.Errorf("export main %s", d)
	}
	if byID[manual]["key"] != nil || byID[manual]["suggestedKey"] != "jobs-child" {
		t.Errorf("export manual %v", byID[manual])
	}
	c.want(c.do("PUT", "/v1/workflows/"+manual+"/key", owner, map[string]any{"key": "jobs/child"}), 409, "taken key")
	c.want(c.do("PUT", "/v1/workflows/"+manual+"/key", owner, map[string]any{"key": "No Good"}), 400, "invalid key")
	if w := c.want(c.do("PUT", "/v1/workflows/"+manual+"/key", owner, map[string]any{"key": "jobs/manual"}), 200, "set key"); str(w, "key") != "jobs/manual" {
		t.Errorf("set key %v", w.body)
	}
	c.want(c.do("PUT", "/v1/workflows/"+manual+"/key", runnerTok, map[string]any{"key": "jobs/x"}), 403, "runner cannot set key")
}

func jsonStr(t *testing.T, v any) string {
	t.Helper()
	if raw, ok := v.(json.RawMessage); ok {
		return string(raw)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
