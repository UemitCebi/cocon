package api_test

import (
	"context"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/blob"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/s3node"
	"cocon.xebi.io/internal/nodes/util"
	"cocon.xebi.io/internal/s3"
	"cocon.xebi.io/internal/s3/s3test"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

// exportWF writes the input rows as CSV to S3, then lists the prefix and
// reads every listed file back.
const exportWF = `{"schemaVersion":2,"name":"order export","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"csv","name":"To CSV","type":"util.convertToFile@1","params":{"format":"csv","fileName":"orders.csv"},"settings":{}},
 {"id":"up","name":"Upload","type":"s3.object@1","credentials":{"s3":{"name":"archive"}},
  "params":{"operation":"upload","bucket":"exports","key":"orders/{{ formatDate(now(), 'yyyy-MM-dd') }}.csv"},"settings":{}},
 {"id":"ls","name":"List","type":"s3.object@1","credentials":{"s3":{"name":"archive"}},
  "params":{"operation":"list","bucket":"exports","prefix":"orders/"},"settings":{}},
 {"id":"get","name":"Download","type":"s3.object@1","credentials":{"s3":{"name":"archive"}},
  "params":{"operation":"download","bucket":"exports","key":"{{ json.key }}"},"settings":{}},
 {"id":"rows","name":"Read CSV","type":"util.extractFromFile@1","params":{"format":"csv"},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"csv","toPort":"main"},{"from":"csv","fromPort":"main","to":"up","toPort":"main"},
  {"from":"up","fromPort":"main","to":"ls","toPort":"main"},{"from":"ls","fromPort":"main","to":"get","toPort":"main"},
  {"from":"get","fromPort":"main","to":"rows","toPort":"main"}]}`

// TestS3Node is the 4d reference for S3 (ADR 0037): a person creates the s3
// credential, fixtures must pin the S3 nodes, and a published workflow
// uploads a generated CSV to the s3test server, lists it and reads it back.
func TestS3Node(t *testing.T) {
	st, _ := storetest.SetupURL(t)
	fs, err := blob.NewFS(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	st.SetBlobs(fs)
	ctx := context.Background()
	cfg := s3test.Start(t, "exports")

	loopback := netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}
	reg := registry.New().Register(core.All()...).Register(util.All()...).
		Register(testrun.Pinned{}, s3node.New(netguard.NewClient(loopback, netguard.Options{}))).
		RegisterCredentialTypes(s3node.CredentialType())
	c, svc := newServerWith(t, st, reg)
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Finance"}), 201, "project"), "id")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "archive", "type": "s3",
		"data": map[string]any{"accessKeyId": cfg.AccessKeyID, "secretAccessKey": cfg.SecretAccessKey, "endpoint": cfg.Endpoint}}), 201, "credential")

	wfs := bundle(t, "finance/order-export", exportWF)
	pinAll := map[string]any{
		"up":   map[string]any{"main": []any{map[string]any{"key": "orders/x.csv"}}},
		"ls":   map[string]any{"main": []any{map[string]any{"key": "orders/x.csv"}}},
		"get":  map[string]any{"main": []any{map[string]any{"key": "orders/x.csv"}}},
		"rows": map[string]any{"main": []any{map[string]any{"id": "1"}}}, // the pinned download has no file
	}
	rep := c.want(c.do("POST", "/v1/projects/"+pid+"/tests", owner, map[string]any{"workflows": wfs, "fixtures": []any{
		map[string]any{"key": "finance/order-export", "name": "unpinned", "fixture": map[string]any{"input": []any{map[string]any{"id": 1}}, "expect": map[string]any{}}},
		map[string]any{"key": "finance/order-export", "name": "pinned", "fixture": map[string]any{"input": []any{map[string]any{"id": 1}},
			"pin":    pinAll,
			"expect": map[string]any{"nodes": map[string]any{"csv": map[string]any{"main": map[string]any{"count": 1}}}}}},
	}}), 200, "tests")
	for _, x := range rep.body["results"].([]any) {
		res := x.(map[string]any)
		if want := res["name"] == "pinned"; res["passed"] != want {
			t.Errorf("%s: %s", res["name"], fmtJSON(res))
		}
	}
	client, err := s3.New(cfg, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	if objs, _, err := client.List(ctx, "exports", "", "", 10); err != nil || len(objs) != 0 {
		t.Fatalf("tests wrote to S3: %v %v", objs, err)
	}

	wid := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{"workflows": wfs, "publish": true}), 200, "deploy"))["finance/order-export"]["workflowId"].(string)
	start := c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", owner, map[string]any{"input": []any{
		map[string]any{"id": 1, "total": 10.5}, map[string]any{"id": 2, "total": 7}}}), 202, "run")
	eid := str(start, "executionId")
	if ex := c.waitExecution(owner, eid); str(ex, "status") != "succeeded" {
		t.Fatalf("execution %s", fmtJSON(ex.body))
	}

	objs, _, err := client.List(ctx, "exports", "orders/", "", 10)
	if err != nil || len(objs) != 1 || !strings.HasPrefix(objs[0].Key, "orders/20") {
		t.Fatalf("objects %v %v", objs, err)
	}
	rc, obj, err := client.Get(ctx, "exports", objs[0].Key)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !strings.HasPrefix(string(body), "id,total\n1,10.5\n") || obj.ContentType != "text/csv" {
		t.Errorf("object %q %+v", body, obj)
	}

	rows := c.want(c.do("GET", "/v1/executions/"+eid+"/node-runs/rows", owner, nil), 200, "rows run")
	if out := fmtJSON(rows.body); !strings.Contains(out, `"total":"10.5"`) || strings.Contains(out, cfg.SecretAccessKey) {
		t.Errorf("rows run %s", out)
	}
}
