package api_test

import (
	"context"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/blob"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/sftpnode"
	"cocon.xebi.io/internal/nodes/sftpnode/sftptest"
	"cocon.xebi.io/internal/nodes/util"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

// pickupWF picks up the CSV files a partner dropped in /inbox, reads their
// rows and moves each file to /done.
const pickupWF = `{"schemaVersion":2,"name":"partner pickup","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"ls","name":"List","type":"sftp.file@1","credentials":{"sftp":{"name":"partner"}},
  "params":{"operation":"list","path":"/inbox","pattern":"*.csv"},"settings":{}},
 {"id":"get","name":"Download","type":"sftp.file@1","credentials":{"sftp":{"name":"partner"}},
  "params":{"operation":"download","path":"{{ json.path }}"},"settings":{}},
 {"id":"rows","name":"Read CSV","type":"util.extractFromFile@1","params":{"format":"csv"},"settings":{}},
 {"id":"mv","name":"Move to done","type":"sftp.file@1","credentials":{"sftp":{"name":"partner"}},
  "params":{"operation":"rename","path":"{{ json.path }}","newPath":"/done/{{ json.name }}","createDirs":true},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"ls","toPort":"main"},{"from":"ls","fromPort":"main","to":"get","toPort":"main"},
  {"from":"get","fromPort":"main","to":"rows","toPort":"main"},{"from":"get","fromPort":"main","to":"mv","toPort":"main"}]}`

// TestSFTPNode is the 4d reference for SFTP (ADR 0039): a person creates
// the sftp credential with a pinned host key, fixtures must pin the SFTP
// nodes, and a published workflow picks up the partner's CSV files, reads
// them and moves them to /done.
func TestSFTPNode(t *testing.T) {
	st, _ := storetest.SetupURL(t)
	fs, err := blob.NewFS(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	st.SetBlobs(fs)
	ctx := context.Background()
	srv := sftptest.Start(t)
	files := srv.Client(t)
	if err := files.MkdirAll("/inbox"); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"/inbox/orders-1.csv": "id,total\n1,10.5\n", "/inbox/orders-2.csv": "id,total\n2,7\n", "/inbox/readme.txt": "hi"} {
		f, err := files.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(body))
		_ = f.Close()
	}

	loopback := netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}
	reg := registry.New().Register(core.All()...).Register(util.All()...).
		Register(testrun.Pinned{}, sftpnode.New(loopback)).
		RegisterCredentialTypes(sftpnode.CredentialType())
	c, svc := newServerWith(t, st, reg)
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Finance"}), 201, "project"), "id")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "partner", "type": "sftp",
		"data": map[string]any{"host": srv.Host, "port": strconv.Itoa(srv.Port), "username": srv.User, "privateKey": srv.ClientKey,
			"hostKey": srv.HostKey}}), 201, "credential")

	wfs := bundle(t, "finance/partner-pickup", pickupWF)
	pinAll := map[string]any{
		"ls":   map[string]any{"main": []any{map[string]any{"path": "/inbox/x.csv", "name": "x.csv"}}},
		"get":  map[string]any{"main": []any{map[string]any{"path": "/inbox/x.csv", "name": "x.csv"}}},
		"rows": map[string]any{"main": []any{map[string]any{"id": "1"}}}, // the pinned download has no file
		"mv":   map[string]any{"main": []any{map[string]any{"path": "/inbox/x.csv", "newPath": "/done/x.csv"}}},
	}
	rep := c.want(c.do("POST", "/v1/projects/"+pid+"/tests", owner, map[string]any{"workflows": wfs, "fixtures": []any{
		map[string]any{"key": "finance/partner-pickup", "name": "unpinned", "fixture": map[string]any{"input": []any{map[string]any{}}, "expect": map[string]any{}}},
		map[string]any{"key": "finance/partner-pickup", "name": "pinned", "fixture": map[string]any{"input": []any{map[string]any{}},
			"pin":    pinAll,
			"expect": map[string]any{"nodes": map[string]any{"mv": map[string]any{"main": map[string]any{"count": 1}}}}}},
	}}), 200, "tests")
	for _, x := range rep.body["results"].([]any) {
		res := x.(map[string]any)
		if want := res["name"] == "pinned"; res["passed"] != want {
			t.Errorf("%s: %s", res["name"], fmtJSON(res))
		}
	}
	if _, err := files.Stat("/done"); err == nil {
		t.Fatal("tests touched the SFTP server")
	}

	wid := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{"workflows": wfs, "publish": true}), 200, "deploy"))["finance/partner-pickup"]["workflowId"].(string)
	start := c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", owner, map[string]any{"input": []any{map[string]any{}}}), 202, "run")
	eid := str(start, "executionId")
	if ex := c.waitExecution(owner, eid); str(ex, "status") != "succeeded" {
		t.Fatalf("execution %s", fmtJSON(ex.body))
	}

	left, err := files.ReadDir("/inbox")
	if err != nil || len(left) != 1 || left[0].Name() != "readme.txt" {
		t.Errorf("inbox after pickup: %v %v", left, err)
	}
	done, err := files.ReadDir("/done")
	if err != nil || len(done) != 2 {
		t.Errorf("done: %v %v", done, err)
	}
	rows := c.want(c.do("GET", "/v1/executions/"+eid+"/node-runs/rows", owner, nil), 200, "rows run")
	if out := fmtJSON(rows.body); !strings.Contains(out, `"total":"10.5"`) || !strings.Contains(out, `"total":"7"`) || strings.Contains(out, "PRIVATE KEY") {
		t.Errorf("rows run %s", out)
	}
}
