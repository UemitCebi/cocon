package api_test

import (
	"context"
	"net"
	"net/mail"
	"net/netip"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/blob"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/email"
	"cocon.xebi.io/internal/nodes/email/emailtest"
	"cocon.xebi.io/internal/nodes/util"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

// reportWF turns the input rows into one CSV file and mails it.
const reportWF = `{"schemaVersion":2,"name":"daily report","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"csv","name":"To CSV","type":"util.convertToFile@1","params":{"format":"csv","fileName":"orders.csv"},"settings":{}},
 {"id":"mail","name":"Send report","type":"email.send@1","credentials":{"smtp":{"name":"mailer"}},
  "params":{"to":"Finance <finance@example.com>","subject":"Orders for {{ formatDate(now(), 'yyyy-MM-dd') }}",
   "text":"The daily order report is attached.","attachments":["data"]},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"csv","toPort":"main"},{"from":"csv","fromPort":"main","to":"mail","toPort":"main"}]}`

// TestSendEmailNode is the 4d reference for SMTP (ADR 0036): a person creates
// the smtp credential, fixtures must pin the email node, and a published
// workflow mails a generated CSV through a fake SMTP server with STARTTLS.
func TestSendEmailNode(t *testing.T) {
	st, _ := storetest.SetupURL(t)
	fs, err := blob.NewFS(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	st.SetBlobs(fs)
	ctx := context.Background()
	srv := emailtest.NewServer(t, nil)
	host, port, _ := net.SplitHostPort(srv.Addr)

	loopback := netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	reg := registry.New().Register(core.All()...).Register(util.All()...).
		Register(testrun.Pinned{}, email.New(loopback, email.Options{RootCAs: srv.Roots})).
		RegisterCredentialTypes(email.CredentialType())
	c, svc := newServerWith(t, st, reg)
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Finance"}), 201, "project"), "id")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "mailer", "type": "smtp",
		"data": map[string]any{"host": host, "port": port, "user": "reports", "password": "mail-secret", "from": "Reports <reports@example.com>"}}), 201, "credential")

	wfs := bundle(t, "finance/daily-report", reportWF)
	rep := c.want(c.do("POST", "/v1/projects/"+pid+"/tests", owner, map[string]any{"workflows": wfs, "fixtures": []any{
		map[string]any{"key": "finance/daily-report", "name": "unpinned", "fixture": map[string]any{"input": []any{map[string]any{"id": 1}}, "expect": map[string]any{}}},
		map[string]any{"key": "finance/daily-report", "name": "pinned", "fixture": map[string]any{"input": []any{map[string]any{"id": 1}},
			"pin":    map[string]any{"mail": map[string]any{"main": []any{map[string]any{"messageId": "<x@example.com>"}}}},
			"expect": map[string]any{"nodes": map[string]any{"csv": map[string]any{"main": map[string]any{"count": 1}}}}}},
	}}), 200, "tests")
	for _, x := range rep.body["results"].([]any) {
		res := x.(map[string]any)
		if want := res["name"] == "pinned"; res["passed"] != want {
			t.Errorf("%s: %s", res["name"], fmtJSON(res))
		}
	}
	if n := len(srv.Messages()); n != 0 {
		t.Fatalf("tests sent %d messages", n)
	}

	wid := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{"workflows": wfs, "publish": true}), 200, "deploy"))["finance/daily-report"]["workflowId"].(string)
	start := c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", owner, map[string]any{"input": []any{
		map[string]any{"id": 1, "total": 10.5}, map[string]any{"id": 2, "total": 7}}}), 202, "run")
	eid := str(start, "executionId")
	if ex := c.waitExecution(owner, eid); str(ex, "status") != "succeeded" {
		t.Fatalf("execution %s", fmtJSON(ex.body))
	}
	msgs := srv.Messages()
	if len(msgs) != 1 {
		t.Fatalf("%d messages", len(msgs))
	}
	m := msgs[0]
	if !m.TLS || m.User != "reports:mail-secret" || strings.Join(m.Rcpt, ",") != "finance@example.com" {
		t.Errorf("session %+v", m)
	}
	parsed, err := mail.ReadMessage(strings.NewReader(m.Data + "\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s := parsed.Header.Get("Subject"); !strings.HasPrefix(s, "Orders for 20") {
		t.Errorf("subject %q", s)
	}
	if !strings.Contains(m.Data, `filename=orders.csv`) || !strings.Contains(m.Data, "text/csv") {
		t.Errorf("no CSV attachment in\n%s", m.Data)
	}
	nr := c.want(c.do("GET", "/v1/executions/"+eid+"/node-runs/mail", owner, nil), 200, "mail run")
	if out := fmtJSON(nr.body); !strings.Contains(out, strings.Trim(parsed.Header.Get("Message-ID"), "<>")) || strings.Contains(out, "mail-secret") {
		t.Errorf("node run %s", out)
	}
}
