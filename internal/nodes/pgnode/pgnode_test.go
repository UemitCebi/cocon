package pgnode_test

import (
	"context"
	"encoding/json"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/pgnode"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

type obj = map[string]any

// target starts a database with a test table and returns a credential for it.
func target(t *testing.T) sdk.Credential {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test (needs Docker)")
	}
	testcontainers.SkipIfProviderIsNotHealthy(t)
	ctx := context.Background()
	ctr, err := postgres.Run(ctx, "postgres:18-alpine", postgres.WithDatabase("shop"), postgres.WithUsername("shop"),
		postgres.WithPassword("p@ss word"), postgres.BasicWaitStrategies())
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ctr.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := ctr.MappedPort(ctx, "5432/tcp")
	if err != nil {
		t.Fatal(err)
	}
	// Built by hand: the password contains characters that need escaping.
	u := url.URL{Scheme: "postgres", User: url.UserPassword("shop", "p@ss word"), Host: host + ":" + port.Port(), Path: "/shop", RawQuery: "sslmode=disable"}
	dsn := u.String()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, `CREATE TABLE orders (
		id bigint PRIMARY KEY, customer text NOT NULL, total numeric(12,2), meta jsonb,
		created timestamptz DEFAULT '2026-01-02T03:04:05Z', ref uuid DEFAULT '6f1c1a54-0000-4000-8000-000000000001')`)
	if err != nil {
		t.Fatal(err)
	}
	return sdk.NewCredential("c1", "postgres", obj{"host": host, "port": port.Port(), "database": "shop",
		"user": "shop", "password": "p@ss word", "sslmode": "disable"})
}

func node() *pgnode.Node {
	return pgnode.New(netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}})
}

// run executes the node on items with params; ParamFunc simulates per-item expressions.
func run(t *testing.T, cred sdk.Credential, params obj, items []sdk.Item, perItem func(name string, i int) (any, bool, error)) ([]sdk.Item, error) {
	t.Helper()
	if err := node().ValidateParams(params); err != nil {
		t.Fatalf("params invalid: %v", err)
	}
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": items}, Params: params, ParamFunc: perItem,
		Credentials: map[string]sdk.Credential{"db": cred}}
	out, err := sdktest.Run(context.Background(), node(), in)
	return out.Ports["main"], err
}

func TestPostgres(t *testing.T) {
	cred := target(t)
	two := sdktest.Items(obj{"id": json.Number("9007199254740993"), "name": "ada"}, obj{"id": json.Number("2"), "name": "bob"})
	fromItem := func(name string, i int) (any, bool, error) { // columns: {id: {{ json.id }}, customer: {{ json.name }}, …}
		if name != "columns" {
			return nil, false, nil
		}
		return obj{"id": two[i].JSON["id"], "customer": two[i].JSON["name"], "total": json.Number("19.99"),
			"meta": obj{"big": json.Number("12345678901234567890")}}, true, nil
	}

	t.Run("insert returns rows with exact values", func(t *testing.T) {
		got, err := run(t, cred, obj{"operation": "insert", "table": "public.orders", "columns": obj{"id": nil, "customer": nil, "total": nil, "meta": nil}}, two, fromItem)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 {
			t.Fatalf("got %v", got)
		}
		r := got[0].JSON
		if r["id"] != int64(9007199254740993) || r["total"] != json.Number("19.99") || r["customer"] != "ada" {
			t.Errorf("row %v", r)
		}
		if r["meta"].(map[string]any)["big"].(json.Number) != "12345678901234567890" {
			t.Errorf("jsonb lost precision: %v", r["meta"])
		}
		if r["created"] != "2026-01-02T03:04:05Z" || r["ref"] != "6f1c1a54-0000-4000-8000-000000000001" {
			t.Errorf("time/uuid %v %v", r["created"], r["ref"])
		}
		if got[1].Lineage[0].Index != 1 {
			t.Errorf("lineage %v", got[1].Lineage)
		}
	})

	t.Run("parameterized query; injection stays a value", func(t *testing.T) {
		evil := sdktest.Items(obj{"name": "x' OR '1'='1"}, obj{"name": "ada"})
		got, err := run(t, cred, obj{"query": "SELECT id, customer FROM orders WHERE customer = $1"}, evil,
			func(name string, i int) (any, bool, error) {
				if name == "parameters" {
					return []any{evil[i].JSON["name"]}, true, nil
				}
				return nil, false, nil
			})
		if err != nil || len(got) != 1 || got[0].JSON["customer"] != "ada" {
			t.Fatalf("got %v %v", got, err)
		}
	})

	t.Run("update and upsert", func(t *testing.T) {
		got, err := run(t, cred, obj{"operation": "update", "table": "orders", "columns": obj{"total": json.Number("5")}, "where": obj{"customer": "bob"}},
			sdktest.Items(obj{}), nil)
		if err != nil || len(got) != 1 || got[0].JSON["total"] != json.Number("5.00") {
			t.Fatalf("update %v %v", got, err)
		}
		got, err = run(t, cred, obj{"operation": "upsert", "table": "orders", "conflictColumns": []any{"id"},
			"columns": obj{"id": json.Number("2"), "customer": "bob2"}}, sdktest.Items(obj{}), nil)
		if err != nil || got[0].JSON["customer"] != "bob2" {
			t.Fatalf("upsert %v %v", got, err)
		}
	})

	t.Run("statement without rows reports rowsAffected", func(t *testing.T) {
		got, err := run(t, cred, obj{"query": "DELETE FROM orders WHERE id = $1", "parameters": []any{json.Number("2")}}, sdktest.Items(obj{}), nil)
		if err != nil || got[0].JSON["rowsAffected"] != int64(1) {
			t.Fatalf("got %v %v", got, err)
		}
	})

	t.Run("errors are classified", func(t *testing.T) {
		_, err := run(t, cred, obj{"query": "SELEC 1"}, sdktest.Items(obj{}), nil)
		if err == nil || sdk.IsRetryable(err) || !strings.Contains(err.Error(), "42601") {
			t.Errorf("syntax: %v", err)
		}
		_, err = run(t, cred, obj{"operation": "insert", "table": "orders", "columns": obj{"id": json.Number("9007199254740993"), "customer": "dup"}}, sdktest.Items(obj{}), nil)
		if err == nil || !strings.Contains(err.Error(), "23505") {
			t.Errorf("duplicate: %v", err)
		}
		bad := sdk.NewCredential("c", "postgres", obj{"host": "127.0.0.1", "port": cred.String("port"), "database": "shop", "user": "shop", "password": "wrong", "sslmode": "disable"})
		_, err = run(t, bad, obj{"query": "SELECT 1"}, sdktest.Items(obj{}), nil)
		if err == nil || sdk.IsRetryable(err) || strings.Contains(err.Error(), "wrong") {
			t.Errorf("auth: %v", err)
		}
	})

	t.Run("internal destinations are blocked by default", func(t *testing.T) {
		in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{})}, Params: obj{"query": "SELECT 1"},
			Credentials: map[string]sdk.Credential{"db": cred}}
		_, err := sdktest.Run(context.Background(), pgnode.New(netguard.Policy{}), in)
		if !netguard.IsBlocked(err) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestValidateParams(t *testing.T) {
	bad := []obj{
		{},
		{"query": "SELECT * FROM t WHERE id = {{ json.id }}"},
		{"operation": "drop"},
		{"operation": "insert", "table": "orders; DROP TABLE x", "columns": obj{"a": 1}},
		{"operation": "insert", "table": "{{ json.t }}", "columns": obj{"a": 1}},
		{"operation": "insert", "table": "a.b.c", "columns": obj{"a": 1}},
		{"operation": "insert", "table": "t", "columns": obj{}},
		{"operation": "insert", "table": "t", "columns": obj{"a b": 1}},
		{"operation": "update", "table": "t", "columns": obj{"a": 1}},
		{"operation": "upsert", "table": "t", "columns": obj{"a": 1}},
		{"operation": "upsert", "table": "t", "columns": obj{"a": 1}, "conflictColumns": []any{"x;y"}},
	}
	for _, p := range bad {
		if err := node().ValidateParams(p); err == nil {
			t.Errorf("%v accepted", p)
		}
	}
	good := []obj{
		{"query": "SELECT 1"},
		{"operation": "insert", "table": "s.t", "columns": obj{"a": "{{ json.a }}"}},
		{"operation": "update", "table": "t", "columns": obj{"a": 1}, "where": obj{"id": "{{ json.id }}"}},
	}
	for _, p := range good {
		if err := node().ValidateParams(p); err != nil {
			t.Errorf("%v rejected: %v", p, err)
		}
	}
}

func TestExpressionInQueryRejectedOnSave(t *testing.T) {
	reg := registry.New().Register(core.All()...).Register(node())
	def, err := workflow.Parse([]byte(`{"schemaVersion":2,"name":"w","settings":{},"nodes":[
		{"id":"t","name":"t","type":"core.manualTrigger@1","settings":{}},
		{"id":"q","name":"q","type":"postgres.query@1","params":{"query":"SELECT * FROM t WHERE id = {{ json.id }}"},"credentials":{"db":{"id":"00000000-0000-0000-0000-000000000001"}},"settings":{}}],
		"connections":[{"from":"t","fromPort":"main","to":"q","toPort":"main"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = graph.Compile(def, reg)
	if err == nil || !strings.Contains(err.Error(), "must not contain expressions") || !strings.Contains(err.Error(), "nodes[1].params") {
		t.Fatalf("got %v", err)
	}
}
