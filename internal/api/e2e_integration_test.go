package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/codenode"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/nodes/pgnode"
	"cocon.xebi.io/internal/store/storetest"
)

// e2eWorkflow is the slice 1 reference workflow (SPEC §4.2):
// Manual Trigger → HTTP Request → IF → (Set | Code) → Merge → Postgres insert.
// %s is the order service URL.
const e2eWorkflow = `{"schemaVersion":2,"name":"order sync","settings":{"vars":{"fee":2.5}},"nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"fetch","name":"Fetch order","type":"http.request@1","params":{"method":"GET","url":"%s/orders/{{ json.id }}"},"settings":{"retry":{"maxAttempts":3,"backoff":"fixed","initialDelay":"10ms"}}},
 {"id":"paid","name":"Paid?","type":"core.if@1","params":{"condition":"{{ json.body.status == 'paid' }}"},"settings":{}},
 {"id":"done","name":"Mark done","type":"core.set@1","params":{"fields":{"orderId":"{{ json.body.id }}","total":"{{ json.body.total }}","state":"done"}},"settings":{}},
 {"id":"dun","name":"Add fee","type":"core.code@1","params":{"mode":"perItem","code":"return { json: { orderId: item.json.body.id, total: item.json.body.total + $vars.fee, state: 'dunning' } };"},"settings":{}},
 {"id":"all","name":"All","type":"core.merge@1","settings":{}},
 {"id":"save","name":"Save","type":"postgres.query@1","params":{"operation":"insert","table":"public.orders","columns":{"id":"{{ json.orderId }}","total":"{{ json.total }}","state":"{{ json.state }}"}},"credentials":{"db":{"id":"%s"}},"settings":{}}],
 "connections":[
  {"from":"t","fromPort":"main","to":"fetch","toPort":"main"},
  {"from":"fetch","fromPort":"main","to":"paid","toPort":"main"},
  {"from":"paid","fromPort":"true","to":"done","toPort":"main"},
  {"from":"paid","fromPort":"false","to":"dun","toPort":"main"},
  {"from":"done","fromPort":"main","to":"all","toPort":"input1"},
  {"from":"dun","fromPort":"main","to":"all","toPort":"input2"},
  {"from":"all","fromPort":"main","to":"save","toPort":"main"}]}`

// TestSlice1EndToEnd builds, publishes and runs the slice 1 reference
// workflow through the API against a real HTTP service and a real Postgres.
func TestSlice1EndToEnd(t *testing.T) {
	st, appURL := storetest.SetupURL(t)
	loopback := netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}
	reg := registry.New().Register(core.All()...).
		Register(httpnode.New(netguard.NewClient(loopback, netguard.Options{})), pgnode.New(loopback), codenode.New()).
		RegisterCredentialTypes(httpnode.CredentialTypes()...).RegisterCredentialTypes(pgnode.CredentialType())
	c, svc := newServerWith(t, st, reg)
	ctx := context.Background()

	// Target database: its own database and role in the same container.
	u, err := url.Parse(storetest.WithUser(t, appURL, "cocon"))
	if err != nil {
		t.Fatal(err)
	}
	super, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`CREATE ROLE shop LOGIN PASSWORD 'shop-pass'`, `CREATE DATABASE shop OWNER shop`} {
		if _, err := super.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_ = super.Close(ctx)
	u.User, u.Path = url.UserPassword("shop", "shop-pass"), "/shop"
	shop, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shop.Close(ctx) }()
	if _, err := shop.Exec(ctx, `CREATE TABLE orders (id bigint PRIMARY KEY, total numeric(12,2) NOT NULL, state text NOT NULL)`); err != nil {
		t.Fatal(err)
	}

	// Order service; the first call for order 2 fails once to exercise the retry policy.
	orders := map[string]string{"1": `{"id":1,"total":100,"status":"paid"}`, "2": `{"id":2,"total":40.5,"status":"open"}`, "3": `{"id":3,"total":7,"status":"paid"}`}
	var failed atomic.Bool
	svcSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/orders/")
		if id == "2" && failed.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		body, ok := orders[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, body)
	}))
	defer svcSrv.Close()

	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Orders"}), 201, "project"), "id")
	cred := c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "shop db", "type": "postgres",
		"data": map[string]any{"host": u.Hostname(), "port": u.Port(), "database": "shop", "user": "shop", "password": "shop-pass", "sslmode": "disable"}}), 201, "credential")

	// Create, publish, run.
	wf := c.want(c.do("POST", "/v1/projects/"+pid+"/workflows", owner, map[string]any{"definition": def(t, fmt.Sprintf(e2eWorkflow, svcSrv.URL, str(cred, "id")))}), 201, "create")
	if wf.body["issues"] != nil {
		t.Fatalf("issues %v", wf.body["issues"])
	}
	wid := str(wf, "id")
	c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", owner, map[string]any{"message": "v1"}), 201, "publish")
	start := c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", owner, map[string]any{"input": []any{map[string]any{"id": 1}, map[string]any{"id": 2}, map[string]any{"id": 3}}}), 202, "start")
	eid := str(start, "executionId")
	ex := c.waitExecution(owner, eid)
	if str(ex, "status") != "succeeded" {
		t.Fatalf("execution %v", fmtJSON(ex.body))
	}
	if runs := ex.body["nodeRuns"].([]any); len(runs) != 7 {
		t.Fatalf("node runs %v", fmtJSON(runs))
	}

	// The retry policy absorbed the transient 503.
	if nr := c.want(c.do("GET", "/v1/executions/"+eid+"/node-runs/fetch", owner, nil), 200, "fetch run"); nr.body["attempt"] != 2.0 {
		t.Errorf("fetch attempt %v", nr.body["attempt"])
	}
	// Every node's output is queryable; the insert returns the stored rows.
	save := c.want(c.do("GET", "/v1/executions/"+eid+"/node-runs/save", owner, nil), 200, "save run")
	if out := fmtJSON(save.body["outputs"]); !strings.Contains(out, `"state":"dunning"`) {
		t.Errorf("save outputs %s", out)
	}
	if s := fmtJSON(save.body["schemas"]); !strings.Contains(s, `"state"`) {
		t.Errorf("save schemas %s", s)
	}

	// The rows are in the target database: Set branch first, then Code branch.
	rows, err := shop.Query(ctx, `SELECT id, total::text, state FROM orders ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var id int64
		var total, state string
		if err := rows.Scan(&id, &total, &state); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%d:%s:%s", id, total, state))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := "1:100.00:done 2:43.00:dunning 3:7.00:done"; strings.Join(got, " ") != want {
		t.Errorf("rows %v, want %s", got, want)
	}

	// A failing item (unknown order, 404 is permanent) fails the execution;
	// the error names the item and its input stays queryable.
	start = c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", owner, map[string]any{"input": []any{map[string]any{"id": 1}, map[string]any{"id": 99}}}), 202, "start failing")
	eid = str(start, "executionId")
	ex = c.waitExecution(owner, eid)
	fetch := c.want(c.do("GET", "/v1/executions/"+eid+"/node-runs/fetch", owner, nil), 200, "failed fetch run")
	if str(ex, "status") != "failed" || str(fetch, "status") != "failed" || !strings.Contains(fmtJSON(fetch.body["error"]), "item 1") || !strings.Contains(fmtJSON(fetch.body["error"]), "404") {
		t.Fatalf("failed execution %s; fetch %s", fmtJSON(ex.body), fmtJSON(fetch.body))
	}
	trigger := c.want(c.do("GET", "/v1/executions/"+eid+"/node-runs/t", owner, nil), 200, "trigger run")
	if out := fmtJSON(trigger.body["outputs"]); !strings.Contains(out, `"id":99`) {
		t.Errorf("failing item not queryable: %s", out)
	}
	if n, err := countRows(ctx, shop); err != nil || n != 3 {
		t.Errorf("rows after failed run %d %v", n, err)
	}
}

func countRows(ctx context.Context, conn *pgx.Conn) (n int, err error) {
	err = conn.QueryRow(ctx, `SELECT count(*) FROM orders`).Scan(&n)
	return n, err
}
