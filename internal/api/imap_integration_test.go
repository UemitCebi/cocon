package api_test

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/blob"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/imapnode"
	"cocon.xebi.io/internal/nodes/imapnode/imaptest"
	"cocon.xebi.io/internal/nodes/util"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/testrun"
)

// invoiceMailWF is the IMAP polling trigger (ADR 0041): read the messages
// after the saved cursor, save the newest cursor (its own branch, so it
// advances even when every message is a repeat), skip messages already
// handled, and parse each CSV attachment.
const invoiceMailWF = `{"schemaVersion":2,"name":"invoice mail","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"read","name":"Read mail","type":"imap.read@1","credentials":{"imap":{"name":"invoices"}},
  "params":{"mailbox":"INBOX","cursor":"{{ state.inbox }}"},"settings":{}},
 {"id":"mark","name":"Save cursor","type":"core.setState@1","params":{"set":{"inbox":"{{ json.cursor }}"}},"settings":{}},
 {"id":"new","name":"Only new","type":"core.dedupe@1","params":{"key":"{{ json.messageId }}"},"settings":{}},
 {"id":"rows","name":"Read CSV","type":"util.extractFromFile@1","params":{"format":"csv","binaryField":"attachment0"},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"read","toPort":"main"},{"from":"read","fromPort":"main","to":"mark","toPort":"main"},
  {"from":"read","fromPort":"main","to":"new","toPort":"main"},{"from":"new","fromPort":"main","to":"rows","toPort":"main"}]}`

func invoiceMail(n int) string {
	return fmt.Sprintf(`From: Supplier <billing@supplier.example>
To: invoices@example.com
Subject: Invoice %[1]d
Message-ID: <inv-%[1]d@supplier.example>
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="b"

--b
Content-Type: text/plain

Invoice %[1]d attached.
--b
Content-Type: text/csv
Content-Disposition: attachment; filename="invoice-%[1]d.csv"

id,total
%[1]d,%[1]d0.00
--b--
`, n)
}

// TestIMAPTrigger is the 4d reference for IMAP (ADR 0041) and
// deduplication (ADR 0040): a person creates the imap credential; fixtures
// must pin the IMAP node; published runs pick up only new mail, keep their
// cursor in workflow state, and skip mail they handled before even after
// the mailbox's UIDVALIDITY changed.
func TestIMAPTrigger(t *testing.T) {
	st, _ := storetest.SetupURL(t)
	fs, err := blob.NewFS(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	st.SetBlobs(fs)
	ctx := context.Background()
	srv := imaptest.Start(t)
	srv.Append(t, "INBOX", invoiceMail(1))
	srv.Append(t, "INBOX", invoiceMail(2))

	loopback := netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}
	reg := registry.New().Register(core.All()...).Register(util.All()...).
		Register(testrun.Pinned{}, imapnode.New(loopback, imapnode.Options{RootCAs: srv.RootCAs})).
		RegisterCredentialTypes(imapnode.CredentialType())
	c, svc := newServerWith(t, st, reg)
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Finance"}), 201, "project"), "id")
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "invoices", "type": "imap",
		"data": map[string]any{"host": srv.Host, "port": strconv.Itoa(srv.TLSPort), "user": srv.User, "password": srv.Password}}), 201, "credential")

	wfs := bundle(t, "finance/invoice-mail", invoiceMailWF)
	pinned := map[string]any{"read": map[string]any{"main": []any{
		map[string]any{"messageId": "a@x", "cursor": "1:1"}, map[string]any{"messageId": "a@x", "cursor": "1:2"}}},
		"rows": map[string]any{"main": []any{map[string]any{"id": "1"}}}}
	rep := c.want(c.do("POST", "/v1/projects/"+pid+"/tests", owner, map[string]any{"workflows": wfs, "fixtures": []any{
		map[string]any{"key": "finance/invoice-mail", "name": "unpinned", "fixture": map[string]any{"input": []any{map[string]any{}}, "expect": map[string]any{}}},
		map[string]any{"key": "finance/invoice-mail", "name": "pinned", "fixture": map[string]any{"input": []any{map[string]any{}}, "pin": pinned,
			"expect": map[string]any{"state": map[string]any{"inbox": "1:2"},
				"nodes": map[string]any{"new": map[string]any{"main": map[string]any{"count": 1}}}}}},
	}}), 200, "tests")
	for _, x := range rep.body["results"].([]any) {
		res := x.(map[string]any)
		if want := res["name"] == "pinned"; res["passed"] != want {
			t.Errorf("%s: %s", res["name"], fmtJSON(res))
		}
	}

	wid := entries(c.want(c.do("POST", "/v1/projects/"+pid+"/deploy", owner, map[string]any{"workflows": wfs, "publish": true}), 200, "deploy"))["finance/invoice-mail"]["workflowId"].(string)
	runOnce := func() (rows string, state string) {
		t.Helper()
		eid := str(c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", owner, map[string]any{"input": []any{map[string]any{}}}), 202, "run"), "executionId")
		if ex := c.waitExecution(owner, eid); str(ex, "status") != "succeeded" {
			t.Fatalf("execution %s", fmtJSON(ex.body))
		}
		r := c.do("GET", "/v1/executions/"+eid+"/node-runs/rows", owner, nil)
		if r.status == 200 {
			rows = fmtJSON(r.body)
		}
		ws := c.want(c.do("GET", "/v1/workflows/"+wid+"/state", owner, nil), 200, "state")
		return rows, fmtJSON(ws.body)
	}

	// Run 1: both invoices; the cursor is saved.
	rows, state := runOnce()
	if !strings.Contains(rows, `"total":"10.00"`) || !strings.Contains(rows, `"total":"20.00"`) || !strings.Contains(state, `"inbox"`) {
		t.Fatalf("run 1: rows %s state %s", rows, state)
	}
	// Run 2: only the new invoice.
	srv.Append(t, "INBOX", invoiceMail(3))
	rows, _ = runOnce()
	if !strings.Contains(rows, `"total":"30.00"`) || strings.Contains(rows, `"total":"10.00"`) {
		t.Fatalf("run 2 rows %s", rows)
	}
	// Run 3: the mailbox was re-created (new UIDVALIDITY) with an old and a
	// new message. Reading starts over; dedupe skips invoice 2.
	srv.Recreate(t, "INBOX")
	srv.Append(t, "INBOX", invoiceMail(2))
	srv.Append(t, "INBOX", invoiceMail(4))
	rows, state = runOnce()
	if !strings.Contains(rows, `"total":"40.00"`) || strings.Contains(rows, `"total":"20.00"`) {
		t.Fatalf("run 3 rows %s", rows)
	}
	// Run 4: nothing new; the rows node does not run.
	rows, state2 := runOnce()
	if strings.Contains(rows, "total") || state2 != state {
		t.Errorf("run 4 rows %s, state %s -> %s", rows, state, state2)
	}
}
