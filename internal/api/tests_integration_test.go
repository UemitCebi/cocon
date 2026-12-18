package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/blob"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/codenode"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/nodes/util"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

const testedLeads = `{"schemaVersion":2,"name":"Leads","settings":{"errorWorkflow":"key:ops/alert"},"nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"fetch","name":"Fetch","type":"http.request@1","params":{"url":"https://example.invalid/leads"},"credentials":{"auth":{"name":"crm"}},"settings":{}},
 {"id":"check","name":"New?","type":"core.if@1","params":{"condition":"{{ json.status == 'new' }}"},"settings":{}},
 {"id":"tag","name":"Tag","type":"core.set@1","params":{"fields":{"tagged":"{{ json.id * 10 }}"}},"settings":{}}],
 "connections":[
  {"from":"t","fromPort":"main","to":"fetch","toPort":"main"},
  {"from":"fetch","fromPort":"main","to":"check","toPort":"main"},
  {"from":"check","fromPort":"true","to":"tag","toPort":"main"}]}`

const testedAlert = `{"schemaVersion":2,"name":"Alert","nodes":[{"id":"t","name":"On error","type":"core.errorTrigger@1","settings":{}}],"connections":[]}`

func TestRunTests(t *testing.T) {
	st := storetest.Setup(t)
	c, svc := newServerWith(t, st, registry.New().Register(core.All()...).Register(httpnode.New(http.DefaultClient), testrun.Pinned{}).
		RegisterCredentialTypes(httpnode.CredentialTypes()...))
	ctx := context.Background()
	tenant, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Sales"}), 201, "project"), "id")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "crm", "type": "httpBearer",
		"data": map[string]any{"token": "t0k3n"}}), 201, "credential")
	u := c.want(c.do("POST", "/v1/users", owner, map[string]any{"email": "run@example.com", "password": "user-password-1"}), 201, "user")
	c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+str(u, "id"), owner, map[string]any{"role": "runner"}), 200, "member")
	runnerTok := str(c.want(c.do("POST", "/v1/auth/login", "", map[string]any{"tenant": "acme", "email": "run@example.com", "password": "user-password-1"}), 200, "login"), "token")

	wfs := bundle(t, "sales/leads", testedLeads, "ops/alert", testedAlert)
	pinned := map[string]any{"fetch": map[string]any{"main": []any{
		map[string]any{"id": 1, "status": "new", "note": "{{ literal }}"},
		map[string]any{"id": 2, "status": "old"}}}}
	fixtures := []map[string]any{
		{"key": "sales/leads", "name": "tags-new", "fixture": map[string]any{"input": map[string]any{}, "pin": pinned,
			"expect": map[string]any{"nodes": map[string]any{
				"fetch": map[string]any{"main": map[string]any{"count": 2}},
				"tag":   map[string]any{"main": map[string]any{"items": []any{map[string]any{"id": 1, "tagged": 10, "note": "{{ literal }}"}}, "match": "subset"}},
			}}}},
		{"key": "sales/leads", "name": "wrong", "fixture": map[string]any{"pin": pinned,
			"expect": map[string]any{"nodes": map[string]any{"tag": map[string]any{"ran": false}}}}},
		{"key": "sales/leads", "name": "unsafe", "fixture": map[string]any{"expect": map[string]any{}}},
		{"key": "sales/other", "name": "missing", "fixture": map[string]any{"expect": map[string]any{}}},
	}
	path := "/v1/projects/" + pid + "/tests"
	c.want(c.do("POST", path, runnerTok, map[string]any{"workflows": wfs, "fixtures": fixtures}), 403, "runner cannot test")
	c.want(c.do("POST", path, owner, map[string]any{"workflows": wfs}), 400, "no fixtures")

	r := c.want(c.do("POST", path, owner, map[string]any{"workflows": wfs, "fixtures": fixtures}), 200, "tests")
	if r.body["passed"] != false {
		t.Errorf("report passed: %v", r.body)
	}
	results := map[string]map[string]any{}
	for _, x := range r.body["results"].([]any) {
		res := x.(map[string]any)
		results[res["name"].(string)] = res
	}
	if res := results["tags-new"]; res["passed"] != true || res["status"] != "succeeded" {
		t.Errorf("tags-new: %v", res)
	}
	if res := results["wrong"]; res["passed"] != false || !strings.Contains(jsonStr(t, res["failures"]), "ran, want not run") || res["executionId"] == nil {
		t.Errorf("wrong: %v", res)
	}
	if res := results["unsafe"]; res["passed"] != false || !strings.Contains(str(resp{body: res}, "error"), "must be pinned or listed in live: fetch") {
		t.Errorf("unsafe: %v", res)
	}
	if res := results["missing"]; !strings.Contains(str(resp{body: res}, "error"), "no workflow with this key") {
		t.Errorf("missing: %v", res)
	}

	// Test runs leave no trace among the project's workflows, and their
	// executions have mode "test".
	if ws := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/workflows", owner, nil), 200, "list")); len(ws) != 0 {
		t.Errorf("test runs created visible workflows: %v", ws)
	}
	ex, err := st.Execution(ctx, tenant, uuid.MustParse(results["tags-new"]["executionId"].(string)))
	if err != nil || ex.Mode != "test" {
		t.Errorf("execution mode %q: %v", ex.Mode, err)
	}

	// An invalid workflow is 422 with the plan; nothing runs.
	bad := bundle(t, "sales/leads", strings.Replace(testedLeads, `"name":"crm"`, `"name":"nope"`, 1), "ops/alert", testedAlert)
	c.want(c.do("POST", path, owner, map[string]any{"workflows": bad, "fixtures": fixtures[:1]}), 422, "invalid workflow")

	// Record: a real execution becomes a fixture that passes when replayed.
	deployed := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{"workflows": wfs}), 200, "deploy"))
	leadsID := deployed["sales/leads"]["workflowId"].(string)
	run := c.want(c.do("POST", "/v1/workflows/"+leadsID+"/executions", owner, map[string]any{"version": "draft", "input": []any{map[string]any{"q": 1}}}), 202, "run")
	execID := str(run, "executionId")
	deadline := time.Now().Add(20 * time.Second)
	for st := ""; st != "failed"; st = str(c.want(c.do("GET", "/v1/executions/"+execID, owner, nil), 200, "poll"), "status") {
		if time.Now().After(deadline) {
			t.Fatalf("execution did not fail: %s", st)
		}
		time.Sleep(100 * time.Millisecond)
	}
	c.want(c.do("GET", "/v1/executions/"+results["tags-new"]["executionId"].(string)+"/fixture", owner, nil), 409, "test runs are not recorded")
	rec := c.want(c.do("GET", "/v1/executions/"+execID+"/fixture", owner, nil), 200, "record")
	if str(rec, "key") != "sales/leads" || !strings.Contains(jsonStr(t, rec.body["warnings"]), "fetch failed in this run") {
		t.Errorf("recording %v", rec.body)
	}
	fx := rec.body["fixture"].(map[string]any)
	if jsonStr(t, fx["input"]) != `[{"q":1}]` || jsonStr(t, fx["expect"].(map[string]any)["nodes"].(map[string]any)["check"]) != `{"ran":false}` {
		t.Errorf("fixture %v", fx)
	}
	// The failure is not reproduced by the pinned node (it emits nothing,
	// so check is skipped as before): only the status differs.
	replay := c.want(c.do("POST", path, owner, map[string]any{"workflows": wfs, "fixtures": []any{
		map[string]any{"key": "sales/leads", "name": "recorded", "fixture": fx}}}), 200, "replay")
	if got := jsonStr(t, replay.body["results"]); !strings.Contains(got, `"failures":[{"message":"execution succeeded, want failed"}]`) {
		t.Errorf("replay %s", got)
	}
	fx["expect"] = map[string]any{"nodes": map[string]any{"fetch": map[string]any{"ran": true}}}
	replay = c.want(c.do("POST", path, owner, map[string]any{"workflows": wfs, "fixtures": []any{
		map[string]any{"key": "sales/leads", "name": "recorded", "fixture": fx}}}), 200, "edited replay")
	if replay.body["passed"] != true {
		t.Errorf("edited replay %v", replay.body)
	}

	// The pinned type is rejected outside test runs.
	hand := strings.Replace(testedLeads, `"type":"http.request@1"`, `"type":"test.pinned@1"`, 1)
	c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{"workflows": bundle(t, "sales/leads", hand, "ops/alert", testedAlert)}), 422, "pinned in deploy")
}

const testedImport = `{"schemaVersion":2,"name":"Import","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"fetch","name":"Fetch","type":"http.request@1","params":{"url":"https://example.invalid/export.csv","responseFormat":"file"},"settings":{}},
 {"id":"parse","name":"Parse","type":"util.extractFromFile@1","params":{"format":"csv"},"settings":{}}],
 "connections":[
  {"from":"t","fromPort":"main","to":"fetch","toPort":"main"},
  {"from":"fetch","fromPort":"main","to":"parse","toPort":"main"}]}`

const testedMail = `{"schemaVersion":2,"name":"Mail","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"read","name":"Read","type":"http.request@1","params":{"url":"https://example.invalid/mail"},"settings":{}},
 {"id":"split","name":"Per attachment","type":"core.splitOut@1","params":{"field":"attachments","binaryFromField":"field"},"settings":{}},
 {"id":"parse","name":"Parse","type":"util.extractFromFile@1","params":{"format":"csv"},"settings":{}},
 {"id":"count","name":"Count rows","type":"core.code@1","params":{"mode":"perItem","readBinary":"text",
  "code":"var f = item.binary.data; return { json: { file: f.fileName, rows: f.data.trim().split('\\n').length - 1 }, binary: item.binary };"},"settings":{}}],
 "connections":[
  {"from":"t","fromPort":"main","to":"read","toPort":"main"},
  {"from":"split","fromPort":"main","to":"count","toPort":"main"},
  {"from":"read","fromPort":"main","to":"split","toPort":"main"},
  {"from":"split","fromPort":"main","to":"parse","toPort":"main"}]}`

// TestFixtureBinary: fixtures pin binary data and assert on it (ADR 0042),
// so a file-parsing workflow is covered without reaching the source.
func TestFixtureBinary(t *testing.T) {
	st, _ := storetest.SetupURL(t)
	fs, err := blob.NewFS(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	st.SetBlobs(fs)
	c, svc := newServerWith(t, st, registry.New().Register(core.All()...).Register(util.All()...).
		Register(httpnode.New(http.DefaultClient), testrun.Pinned{}, codenode.New()))
	_, _, owner, err := svc.Bootstrap(context.Background(), "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Ops"}), 201, "project"), "id")
	wfs := bundle(t, "ops/import", testedImport)

	csv := "id,amount\n1,9.50\n2,12\n"
	pin := map[string]any{"fetch": map[string]any{"main": []any{map[string]any{"status": 200,
		"$binary": map[string]any{"data": map[string]any{"text": csv, "fileName": "export.csv", "mimeType": "text/csv"}}}}}}
	fixture := func(name string, fetchItem map[string]any, parsed []any) map[string]any {
		return map[string]any{"key": "ops/import", "name": name, "fixture": map[string]any{"pin": pin,
			"expect": map[string]any{"nodes": map[string]any{
				"fetch": map[string]any{"main": map[string]any{"items": []any{fetchItem}, "match": "subset"}},
				"parse": map[string]any{"main": map[string]any{"items": parsed}},
			}}}}
	}
	good := fixture("parses", map[string]any{"status": 200, "$binary": map[string]any{"data": map[string]any{
		"text": csv, "fileName": "export.csv", "mimeType": "text/csv", "size": len(csv)}}},
		[]any{map[string]any{"id": "1", "amount": "9.50"}, map[string]any{"id": "2", "amount": "12"}})
	// Without $binary in the expectation, binary data is not compared.
	jsonOnly := fixture("json-only", map[string]any{"status": 200}, []any{map[string]any{"id": "1", "amount": "9.50"}, map[string]any{"id": "2", "amount": "12"}})
	wrong := fixture("wrong-content", map[string]any{"$binary": map[string]any{"data": map[string]any{"text": "id\n"}}},
		[]any{map[string]any{"id": "1", "amount": "9.50"}, map[string]any{"id": "2", "amount": "12"}})
	missing := fixture("missing-name", map[string]any{"$binary": map[string]any{"report": map[string]any{"fileName": "r.pdf"}}},
		[]any{map[string]any{"id": "1", "amount": "9.50"}, map[string]any{"id": "2", "amount": "12"}})

	r := c.want(c.do("POST", "/v1/projects/"+pid+"/tests", owner, map[string]any{"workflows": wfs,
		"fixtures": []any{good, jsonOnly, wrong, missing}}), 200, "tests")
	results := map[string]map[string]any{}
	for _, x := range r.body["results"].([]any) {
		res := x.(map[string]any)
		results[res["name"].(string)] = res
	}
	for _, name := range []string{"parses", "json-only"} {
		if results[name]["passed"] != true {
			t.Errorf("%s: %v", name, results[name])
		}
	}
	if got := jsonStr(t, results["wrong-content"]["failures"]); !strings.Contains(got, `item 0: binary data \"data\": content differs (size 22, want 3)`) {
		t.Errorf("wrong-content: %s", got)
	}
	if got := jsonStr(t, results["missing-name"]["failures"]); !strings.Contains(got, `no binary data \"report\" (has data)`) {
		t.Errorf("missing-name: %s", got)
	}

	// Split Out hands each attachment to its own item as "data" (ADR 0043).
	mail := map[string]any{"key": "ops/mail", "name": "per-attachment", "fixture": map[string]any{
		"pin": map[string]any{"read": map[string]any{"main": []any{map[string]any{
			"attachments": []any{map[string]any{"field": "attachment0"}, map[string]any{"field": "attachment1"}},
			"$binary": map[string]any{
				"attachment0": map[string]any{"text": "no\nA-1\n", "fileName": "a.csv"},
				"attachment1": map[string]any{"text": "no\nB-1\nB-2\n", "fileName": "b.csv"}}}}}},
		"expect": map[string]any{"nodes": map[string]any{
			"split": map[string]any{"main": map[string]any{"items": []any{
				map[string]any{"field": "attachment0", "$binary": map[string]any{"data": map[string]any{"fileName": "a.csv"}}},
				map[string]any{"field": "attachment1", "$binary": map[string]any{"data": map[string]any{"fileName": "b.csv"}}}}}},
			"parse": map[string]any{"main": map[string]any{"items": []any{
				map[string]any{"no": "A-1"}, map[string]any{"no": "B-1"}, map[string]any{"no": "B-2"}}}},
			// The Code node reads the file and passes it on (ADR 0044).
			"count": map[string]any{"main": map[string]any{"items": []any{
				map[string]any{"file": "a.csv", "rows": 1, "$binary": map[string]any{"data": map[string]any{"text": "no\nA-1\n"}}},
				map[string]any{"file": "b.csv", "rows": 2, "$binary": map[string]any{"data": map[string]any{"text": "no\nB-1\nB-2\n"}}}}}},
		}}}}
	r = c.want(c.do("POST", "/v1/projects/"+pid+"/tests", owner, map[string]any{"workflows": bundle(t, "ops/mail", testedMail),
		"fixtures": []any{mail}}), 200, "split out")
	if r.body["passed"] != true {
		t.Errorf("split out: %s", jsonStr(t, r.body["results"]))
	}

	// Binary data in trigger input is refused: triggers cannot be pinned.
	bad := map[string]any{"key": "ops/import", "name": "input", "fixture": map[string]any{"pin": pin,
		"input": map[string]any{"$binary": map[string]any{"data": map[string]any{"text": "x"}}}, "expect": map[string]any{}}}
	r = c.want(c.do("POST", "/v1/projects/"+pid+"/tests", owner, map[string]any{"workflows": wfs, "fixtures": []any{bad}}), 200, "input binary")
	if got := jsonStr(t, r.body["results"]); !strings.Contains(got, "not supported in trigger input") {
		t.Errorf("input binary: %s", got)
	}
}
