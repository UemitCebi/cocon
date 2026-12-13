package runner_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/crypto"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/codenode"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
)

// --- test-only node types -------------------------------------------------

var mainPort = []sdk.Port{{Name: "main"}}

// flaky fails with a retryable error until its counter reaches failTimes.
type flaky struct{ calls atomic.Int32 }

func (*flaky) Describe() sdk.Description {
	return sdk.Description{Type: "test.flaky", Version: 1, Inputs: mainPort, Outputs: mainPort, Idempotent: true}
}
func (f *flaky) Execute(_ context.Context, in sdk.Input, out sdk.Output) error {
	var failTimes int32
	_ = in.ParamInto("failTimes", 0, &failTimes)
	if f.calls.Add(1) <= failTimes {
		return sdk.Retryable(errors.New("temporarily unavailable"))
	}
	return core.NoOp{}.Execute(context.Background(), in, out)
}

// failing always fails permanently.
type failing struct{}

func (failing) Describe() sdk.Description {
	return sdk.Description{Type: "test.fail", Version: 1, Inputs: mainPort, Outputs: mainPort, Idempotent: true}
}
func (failing) Execute(context.Context, sdk.Input, sdk.Output) error {
	return sdk.Permanent(errors.New("boom"))
}

// forge emits an item that references the blob ID in its param "id",
// whether or not the tenant has it.
type forge struct{}

func (forge) Describe() sdk.Description {
	return sdk.Description{Type: "test.forge", Version: 1, Inputs: mainPort, Outputs: mainPort, Idempotent: true}
}
func (forge) Execute(_ context.Context, in sdk.Input, out sdk.Output) error {
	id, _, _ := in.NodeParam("id")
	s, _ := id.(string)
	out.Emit("main", sdk.Item{JSON: map[string]any{}, Binary: map[string]sdk.BlobRef{"data": {ID: s}}})
	return nil
}

// probe reports the Go types a node sees for its parameters (ADR 0022 value
// domain) and optionally emits an item with invalid lineage.
type probe struct{}

func (probe) Describe() sdk.Description {
	return sdk.Description{Type: "test.probe", Version: 1, Inputs: mainPort, Outputs: mainPort, Idempotent: true}
}
func (probe) Execute(_ context.Context, in sdk.Input, out sdk.Output) error {
	typeOf := func(v any, _ bool, err error) string {
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("%T", v)
	}
	for i, it := range in.Items("main") {
		nodeJSON, _, _ := in.NodeParam("nodeJSON")
		out.Emit("main", sdk.Item{JSON: map[string]any{
			"item":     typeOf(it.JSON["n"], true, nil),
			"literal":  typeOf(in.Param("literal", i)),
			"computed": typeOf(in.Param("computed", i)),
			"date":     typeOf(in.Param("date", i)),
			"node":     typeOf(in.NodeParam("literal")),
			"nodeJSON": nodeJSON,
		}, Lineage: []sdk.ItemRef{{Port: "main", Index: i}}})
		if bad, _, _ := in.NodeParam("badLineage"); bad == true {
			out.Emit("main", sdk.Item{JSON: map[string]any{}, Lineage: []sdk.ItemRef{{Port: "main", Index: 99}}})
		}
	}
	return nil
}

// block waits until its context ends (timeouts, cancellation).
type block struct{}

func (block) Describe() sdk.Description {
	return sdk.Description{Type: "test.block", Version: 1, Inputs: mainPort, Outputs: mainPort, Idempotent: true}
}
func (block) Execute(ctx context.Context, _ sdk.Input, _ sdk.Output) error {
	<-ctx.Done()
	return ctx.Err()
}

// gate fails permanently while open is false: a "bug" a test can fix.
type gate struct{ open *atomic.Bool }

func (gate) Describe() sdk.Description {
	return sdk.Description{Type: "test.gate", Version: 1, Inputs: mainPort, Outputs: mainPort, Idempotent: true}
}
func (g gate) Execute(ctx context.Context, in sdk.Input, out sdk.Output) error {
	if !g.open.Load() {
		return sdk.Permanent(errors.New("gate closed"))
	}
	return core.NoOp{}.Execute(ctx, in, out)
}

// recorder is a runner.Observer that keeps node run outcomes.
type recorder struct {
	mu       sync.Mutex
	outcomes map[string][]string // node type → outcomes
	claimed  int
}

func (r *recorder) Claimed(n int, _ time.Duration, _ error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.claimed += n
}

func (r *recorder) NodeRun(nodeType, outcome string, _ time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.outcomes[nodeType] = append(r.outcomes[nodeType], outcome)
}

func (r *recorder) LeaseExpired(string) {}

func (r *recorder) of(nodeType string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.outcomes[nodeType])
}

type panicking struct{}

func (panicking) Describe() sdk.Description {
	return sdk.Description{Type: "test.panic", Version: 1, Inputs: mainPort, Outputs: mainPort, Idempotent: true}
}
func (panicking) Execute(context.Context, sdk.Input, sdk.Output) error { panic("node bug") }

// --- harness ----------------------------------------------------------------

type env struct {
	t       testing.TB
	st      *store.Store
	engine  *runner.Engine
	tenant  uuid.UUID
	project uuid.UUID
	flaky   *flaky
	gate    *atomic.Bool
	obs     *recorder
	stop    func() // stops the workers and the sweeper (idempotent; also on cleanup)
	ctx     context.Context
	log     *slog.Logger
	running *sync.WaitGroup
	nextID  int
	timeout time.Duration // per wait (default 15s)
	vault   *credential.Vault
}

func newEnv(t testing.TB, st *store.Store, workers int, cfg runner.WorkerConfig) *env {
	t.Helper()
	fl := &flaky{}
	open := &atomic.Bool{}
	loopback := netguard.NewClient(netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}, netguard.Options{})
	reg := registry.New().Register(core.All()...).Register(fl, failing{}, gate{open}, block{}, panicking{}, probe{}, forge{}, httpnode.New(loopback), codenode.New()).
		RegisterCredentialTypes(httpnode.CredentialTypes()...)
	master, err := crypto.ParseMasterKey("AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=")
	if err != nil {
		t.Fatal(err)
	}
	vault := credential.NewVault(st, master, reg)
	e := &env{t: t, st: st, engine: runner.New(st, reg, vault), flaky: fl, gate: open, vault: vault, obs: &recorder{outcomes: map[string][]string{}}}
	e.engine.SetObserver(e.obs)
	e.tenant = storetest.Tenant(t, st, fmt.Sprintf("t-%d", time.Now().UnixNano()%1e9))
	e.project = storetest.Project(t, st, e.tenant, "p")

	ctx, cancel := context.WithCancel(context.Background())
	e.ctx = ctx
	e.running = &sync.WaitGroup{}
	e.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	e.addWorkers(workers, cfg)
	e.running.Add(1)
	go func() { defer e.running.Done(); _ = runner.NewSweeper(e.engine, 100*time.Millisecond, e.log).Run(ctx) }()
	var once sync.Once
	e.stop = func() {
		once.Do(func() {
			cancel()
			e.running.Wait()
		})
	}
	t.Cleanup(e.stop)
	return e
}

// addWorkers starts n more workers (stopped by e.stop).
func (e *env) addWorkers(n int, cfg runner.WorkerConfig) {
	for range n {
		c := cfg
		c.ID = fmt.Sprintf("w%d", e.nextID)
		e.nextID++
		e.running.Add(1)
		go func() { defer e.running.Done(); _ = runner.NewWorker(e.engine, c, e.log).Run(e.ctx) }()
	}
}

// deploy stores a definition given as JSON and returns workflow and version IDs.
func (e *env) deploy(defJSON string) (uuid.UUID, string) {
	e.t.Helper()
	def, err := workflow.Parse([]byte(defJSON))
	if err != nil {
		e.t.Fatal(err)
	}
	wf := uuid.Must(uuid.NewV7())
	ctx := context.Background()
	if err := e.st.CreateWorkflow(ctx, e.tenant, e.project, wf, def.Name); err != nil {
		e.t.Fatal(err)
	}
	v, err := e.st.SaveVersion(ctx, e.tenant, wf, def, store.VersionPublished, "", "")
	if err != nil {
		e.t.Fatal(err)
	}
	return wf, v
}

func (e *env) start(wf uuid.UUID, v, input string) uuid.UUID {
	e.t.Helper()
	id, err := e.engine.Start(context.Background(), runner.StartRequest{TenantID: e.tenant, WorkflowID: wf, VersionID: v, Input: json.RawMessage(input)})
	if err != nil {
		e.t.Fatalf("start: %v", err)
	}
	return id
}

// wait polls until the execution is no longer running.
func (e *env) wait(id uuid.UUID) sqlcgen.Execution {
	e.t.Helper()
	timeout := e.timeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		ex, err := e.st.Execution(context.Background(), e.tenant, id)
		if err != nil {
			e.t.Fatal(err)
		}
		if ex.Status != "running" {
			return ex
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatalf("execution %s did not finish", id)
	return sqlcgen.Execution{}
}

// output returns the items a node emitted on a port.
func (e *env) output(id uuid.UUID, node, port string) []map[string]any {
	e.t.Helper()
	raw, err := e.st.LoadOutputItems(context.Background(), e.tenant, id, store.InputRef{FromNode: node, FromPort: port})
	if err != nil {
		e.t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var items []sdk.Item
	if err := dec.Decode(&items); err != nil {
		e.t.Fatal(err)
	}
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i] = it.JSON
	}
	return out
}

func (e *env) nodeRun(id uuid.UUID, node string) sqlcgen.NodeRun {
	e.t.Helper()
	var nr sqlcgen.NodeRun
	err := e.st.InTenant(context.Background(), e.tenant, func(q *sqlcgen.Queries) (err error) {
		nr, err = q.GetNodeRunByKey(context.Background(), sqlcgen.GetNodeRunByKeyParams{ExecutionID: id, NodeID: node})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return nr
}

func wf(nodes, conns string) string {
	return `{"schemaVersion":2,"name":"wf","settings":{},"nodes":[` + nodes + `],"connections":[` + conns + `]}`
}

func node(id, typ, params, settings string) string {
	if params == "" {
		params = "{}"
	}
	if settings == "" {
		settings = "{}"
	}
	return fmt.Sprintf(`{"id":%q,"name":%q,"type":%q,"params":%s,"settings":%s}`, id, id, typ, params, settings)
}

func conn(from, fromPort, to, toPort string) string {
	return fmt.Sprintf(`{"from":%q,"fromPort":%q,"to":%q,"toPort":%q}`, from, fromPort, to, toPort)
}

const trigger = `{"id":"t","name":"t","type":"core.manualTrigger@1","settings":{}}`

// --- tests ------------------------------------------------------------------

func TestEndToEnd(t *testing.T) {
	st := storetest.Setup(t)
	e := newEnv(t, st, 2, runner.WorkerConfig{Lease: time.Second, PollInterval: 200 * time.Millisecond})

	t.Run("split, loop in batches, set, aggregate", func(t *testing.T) {
		w, v := e.deploy(wf(
			strings.Join([]string{trigger,
				node("split", "core.splitOut@1", `{"field":"orders"}`, ""),
				node("loop", "core.loop@1", `{"batchSize":2}`, ""),
				node("mark", "core.set@1", `{"fields":{"processed":true}}`, ""),
				node("agg", "core.aggregate@1", `{"field":"orders"}`, ""),
				node("end", "core.noop@1", "", "")}, ","),
			strings.Join([]string{conn("t", "main", "split", "main"), conn("split", "main", "loop", "main"),
				conn("loop", "loop", "mark", "main"), conn("mark", "main", "loop", "continue"),
				conn("loop", "done", "agg", "main"), conn("agg", "main", "end", "main")}, ",")))
		id := e.start(w, v, `{"orders":[{"id":9007199254740993},{"id":2},{"id":3}]}`)
		if ex := e.wait(id); ex.Status != "succeeded" {
			t.Fatalf("status %s error %s", ex.Status, ex.Error)
		}
		out := e.output(id, "agg", "main")
		orders := out[0]["orders"].([]any)
		if len(orders) != 3 {
			t.Fatalf("aggregated %d orders: %v", len(orders), out)
		}
		first := orders[0].(map[string]any)
		if first["processed"] != true || first["id"].(json.Number).String() != "9007199254740993" {
			t.Errorf("first order %v (large ID must survive exactly)", first)
		}
		// 3 items, batch size 2 → 2 iterations + final run.
		if nr := e.nodeRun(id, "end"); nr.Status != "succeeded" {
			t.Errorf("end status %s", nr.Status)
		}
	})

	t.Run("node run metrics are stored and observed", func(t *testing.T) {
		w, v := e.deploy(wf(trigger+","+node("s", "core.set@1", `{"fields":{"ok":true}}`, ""), conn("t", "main", "s", "main")))
		id := e.start(w, v, `[{"a":1},{"a":2}]`)
		if ex := e.wait(id); ex.Status != "succeeded" {
			t.Fatalf("status %s", ex.Status)
		}
		var m store.RunMetrics
		if err := json.Unmarshal(e.nodeRun(id, "s").Metrics, &m); err != nil {
			t.Fatal(err)
		}
		if m.ItemsIn != 2 || m.ItemsOut != 2 || m.OutputBytes <= 0 || m.DurationMs < 0 {
			t.Errorf("metrics %+v", m)
		}
		runs, err := e.st.NodeRuns(context.Background(), e.tenant, id)
		if err != nil || len(runs) != 2 || runs[1].Metrics == nil || *runs[1].Metrics != m {
			t.Errorf("summary metrics %+v %v", runs, err)
		}
		if got := e.obs.of("core.set@1"); !slices.Contains(got, runner.OutcomeSucceeded) {
			t.Errorf("observed outcomes %v", got)
		}
	})

	t.Run("output schemas are inferred and stored", func(t *testing.T) {
		w, v := e.deploy(wf(trigger+","+node("s", "core.set@1", `{"fields":{"total":"{{ json.qty * 2 }}"}}`, ""), conn("t", "main", "s", "main")))
		id := e.start(w, v, `[{"qty":1,"at":"2026-12-12T10:00:00Z"},{"qty":2,"note":"x"}]`)
		if ex := e.wait(id); ex.Status != "succeeded" {
			t.Fatalf("status %s", ex.Status)
		}
		got, err := e.st.OutputSchemas(context.Background(), e.tenant, id, "s", "")
		if err != nil {
			t.Fatal(err)
		}
		want := `{"type":"object","properties":{"at":{"type":"string","format":"date-time"},"note":{"type":"string"},"qty":{"type":"integer"},"total":{"type":"integer"}},"required":["qty","total"]}`
		if canonical(t, got["main"]) != canonical(t, []byte(want)) { // jsonb reorders keys
			t.Errorf("schema of s.main\ngot  %s\nwant %s", got["main"], want)
		}
		latest, err := e.st.LatestSchemas(context.Background(), e.tenant, w, v)
		if err != nil {
			t.Fatal(err)
		}
		nodes := map[string]bool{}
		for _, ps := range latest {
			nodes[ps.NodeID+"."+ps.Port] = ps.ExecutionID == id && ps.VersionID == v
		}
		if !nodes["t.main"] || !nodes["s.main"] {
			t.Errorf("latest schemas %v", nodes)
		}
		if other, _ := e.st.LatestSchemas(context.Background(), e.tenant, w, "sha256:other"); len(other) != 0 {
			t.Errorf("schemas of another version: %v", other)
		}
	})

	t.Run("retry with backoff until success", func(t *testing.T) {
		w, v := e.deploy(wf(trigger+","+node("f", "test.flaky@1", `{"failTimes":2}`,
			`{"retry":{"maxAttempts":3,"backoff":"fixed","initialDelay":"10ms"}}`), conn("t", "main", "f", "main")))
		id := e.start(w, v, `{}`)
		if ex := e.wait(id); ex.Status != "succeeded" {
			t.Fatalf("status %s", ex.Status)
		}
		if nr := e.nodeRun(id, "f"); nr.Attempt != 3 {
			t.Errorf("attempts = %d, want 3", nr.Attempt)
		}
		if got := e.obs.of("test.flaky@1"); !slices.Equal(got, []string{runner.OutcomeRetrying, runner.OutcomeRetrying, runner.OutcomeSucceeded}) {
			t.Errorf("observed outcomes %v", got)
		}
	})

	t.Run("permanent error fails the execution", func(t *testing.T) {
		w, v := e.deploy(wf(trigger+","+node("x", "test.fail@1", "", `{"retry":{"maxAttempts":5}}`), conn("t", "main", "x", "main")))
		id := e.start(w, v, `{}`)
		ex := e.wait(id)
		nr := e.nodeRun(id, "x")
		if ex.Status != "failed" || nr.Attempt != 1 || !strings.Contains(string(nr.Error), "boom") {
			t.Fatalf("status %s attempt %d error %s (permanent errors are not retried)", ex.Status, nr.Attempt, nr.Error)
		}
	})

	t.Run("onError errorOutput routes the failure", func(t *testing.T) {
		w, v := e.deploy(wf(trigger+","+node("x", "test.fail@1", "", `{"onError":"errorOutput"}`)+","+node("handler", "core.noop@1", "", ""),
			conn("t", "main", "x", "main")+","+conn("x", "error", "handler", "main")))
		id := e.start(w, v, `{}`)
		if ex := e.wait(id); ex.Status != "succeeded" {
			t.Fatalf("status %s", ex.Status)
		}
		if out := e.output(id, "handler", "main"); len(out) != 1 || out[0]["error"] == nil {
			t.Fatalf("handler got %v", out)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		w, v := e.deploy(wf(trigger+","+node("b", "test.block@1", "", `{"timeout":"100ms"}`), conn("t", "main", "b", "main")))
		id := e.start(w, v, `{}`)
		ex := e.wait(id)
		if nr := e.nodeRun(id, "b"); ex.Status != "failed" || !strings.Contains(string(nr.Error), "timed out after 100ms") {
			t.Fatalf("status %s error %s", ex.Status, nr.Error)
		}
	})

	t.Run("panic in node code fails the run, not the worker", func(t *testing.T) {
		w, v := e.deploy(wf(trigger+","+node("p", "test.panic@1", "", ""), conn("t", "main", "p", "main")))
		id := e.start(w, v, `{}`)
		ex := e.wait(id)
		if nr := e.nodeRun(id, "p"); ex.Status != "failed" || !strings.Contains(string(nr.Error), "node panicked") {
			t.Fatalf("status %s error %s", ex.Status, nr.Error)
		}
	})

	t.Run("cancel stops a running node", func(t *testing.T) {
		w, v := e.deploy(wf(trigger+","+node("b", "test.block@1", "", `{"timeout":"1m"}`), conn("t", "main", "b", "main")))
		id := e.start(w, v, `{}`)
		for e.nodeRun(id, "b").Status != "running" {
			time.Sleep(10 * time.Millisecond)
		}
		if err := e.engine.Cancel(context.Background(), e.tenant, id); err != nil {
			t.Fatal(err)
		}
		if ex := e.wait(id); ex.Status != "cancelled" {
			t.Fatalf("status %s", ex.Status)
		}
	})

	t.Run("expressions route and transform items", func(t *testing.T) {
		def := `{"schemaVersion":2,"name":"expr","settings":{"timezone":"Europe/Berlin","vars":{"vip":100}},"nodes":[` +
			strings.Join([]string{trigger,
				node("label", "core.set@1", `{"fields":{"label":"{{ upper(json.name) }} #{{ item.index }}","double":"{{ json.amount * 2 }}","idCopy":"{{ json.id }}","mode":"{{ execution.mode }}"}}`, ""),
				node("big", "core.if@1", `{"condition":"{{ json.amount >= vars.vip }}"}`, ""),
				node("vip", "core.noop@1", "", ""),
				node("rest", "core.filter@1", `{"condition":"{{ json.amount > 0 }}"}`, ""),
				node("route", "core.switch@1", `{"rules":[{"output":"small","condition":"{{ json.amount < 10 }}"},{"output":"medium","condition":"{{ json.amount < 100 }}"}]}`, ""),
				node("small", "core.noop@1", "", ""), node("medium", "core.noop@1", "", ""), node("zero", "core.noop@1", "", "")}, ",") +
			`],"connections":[` + strings.Join([]string{conn("t", "main", "label", "main"), conn("label", "main", "big", "main"),
			conn("big", "true", "vip", "main"), conn("big", "false", "rest", "main"), conn("rest", "discarded", "zero", "main"),
			conn("rest", "main", "route", "main"), conn("route", "small", "small", "main"), conn("route", "medium", "medium", "main")}, ",") + `]}`
		w, v := e.deploy(def)
		id := e.start(w, v, `[{"name":"ada","amount":150,"id":9007199254740993},{"name":"bob","amount":5},{"name":"cy","amount":50},{"name":"dee","amount":0}]`)
		if ex := e.wait(id); ex.Status != "succeeded" {
			t.Fatalf("status %s %s", ex.Status, ex.Error)
		}
		vip := e.output(id, "vip", "main")
		if len(vip) != 1 || vip[0]["label"] != "ADA #0" || vip[0]["double"].(json.Number).String() != "300" ||
			vip[0]["idCopy"].(json.Number).String() != "9007199254740993" || vip[0]["mode"] != "manual" {
			t.Errorf("vip = %v", vip)
		}
		for node, want := range map[string]string{"small": "bob", "medium": "cy", "zero": "dee"} {
			if out := e.output(id, node, "main"); len(out) != 1 || out[0]["name"] != want {
				t.Errorf("%s got %v, want %s", node, out, want)
			}
		}
	})

	t.Run("nodes see one value domain; lineage is validated", func(t *testing.T) {
		params := `{"literal":5,"computed":"{{ json.n * 2 }}","date":"{{ date(\"2026-01-01\") }}","nodeJSON":"{{ json.n }}"}`
		w, v := e.deploy(wf(trigger+","+node("p", "test.probe@1", params, ""), conn("t", "main", "p", "main")))
		id := e.start(w, v, `[{"n":2}]`)
		if ex := e.wait(id); ex.Status != "succeeded" {
			t.Fatalf("status %s %s", ex.Status, ex.Error)
		}
		got := e.output(id, "p", "main")
		want := map[string]any{"item": "json.Number", "literal": "json.Number", "computed": "json.Number", "date": "string", "node": "json.Number"}
		for k, w := range want {
			if got[0][k] != w {
				t.Errorf("%s: %v, want %s", k, got[0][k], w)
			}
		}
		if got[0]["nodeJSON"] != nil {
			t.Errorf("NodeParam must not see an item, got %v", got[0]["nodeJSON"])
		}

		w, v = e.deploy(wf(trigger+","+node("p", "test.probe@1", `{"badLineage":true}`, ""), conn("t", "main", "p", "main")))
		id = e.start(w, v, `[{"n":1}]`)
		ex := e.wait(id)
		if nr := e.nodeRun(id, "p"); ex.Status != "failed" || !strings.Contains(string(nr.Error), "invalid lineage main[99]") {
			t.Fatalf("status %s error %s", ex.Status, nr.Error)
		}
	})

	t.Run("evaluated params are checked against the schema", func(t *testing.T) {
		def := strings.Replace(wf(trigger+","+node("w", "core.wait@1", `{"seconds":"{{ vars.s }}"}`, ""), conn("t", "main", "w", "main")),
			`"settings":{}`, `"settings":{"vars":{"s":40000000}}`, 1)
		w, v := e.deploy(def)
		id := e.start(w, v, `{}`)
		ex := e.wait(id)
		if nr := e.nodeRun(id, "w"); ex.Status != "failed" || !strings.Contains(string(nr.Error), "parameter seconds: must be at most 31622400") {
			t.Fatalf("status %s error %s", ex.Status, nr.Error)
		}
	})

	t.Run("code node sees items, vars and execution; user errors fail the node", func(t *testing.T) {
		def := `{"schemaVersion":2,"name":"code","settings":{"vars":{"rate":0.19}},"nodes":[` +
			strings.Join([]string{trigger,
				node("calc", "core.code@1", `{"code":"console.log('items', items.length);\nreturn items.map(i => ({ json: { gross: Math.round(i.json.net * (1 + $vars.rate) * 100) / 100, mode: $execution.mode } }));"}`, ""),
				node("bad", "core.code@1", `{"mode":"perItem","code":"\nreturn { json: { x: item.json.missing.deep } };"}`, "")}, ",") +
			`],"connections":[` + conn("t", "main", "calc", "main") + "," + conn("calc", "main", "bad", "main") + `]}`
		w, v := e.deploy(def)
		id := e.start(w, v, `[{"net":100},{"net":10}]`)
		ex := e.wait(id)
		calc := e.output(id, "calc", "main")
		if len(calc) != 2 || calc[0]["gross"].(json.Number).String() != "119" || calc[1]["gross"].(json.Number).String() != "11.9" || calc[0]["mode"] != "manual" {
			t.Errorf("calc = %v", calc)
		}
		if nr := e.nodeRun(id, "bad"); ex.Status != "failed" || !strings.Contains(string(nr.Error), "line 2: TypeError") {
			t.Fatalf("status %s error %s", ex.Status, nr.Error)
		}
	})

	t.Run("expression error fails the node with the parameter path", func(t *testing.T) {
		w, v := e.deploy(wf(trigger+","+node("x", "core.set@1", `{"fields":{"r":"{{ json.a / json.b }}"}}`, ""), conn("t", "main", "x", "main")))
		id := e.start(w, v, `{"a":1,"b":"zero"}`)
		ex := e.wait(id)
		if nr := e.nodeRun(id, "x"); ex.Status != "failed" || !strings.Contains(string(nr.Error), "parameter fields: r:") {
			t.Fatalf("status %s error %s", ex.Status, nr.Error)
		}
	})

	t.Run("http request with credential; secrets are redacted", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/leak" { // a server echoing the token in an error
				w.WriteHeader(400)
				_, _ = fmt.Fprintf(w, "bad token %s", r.Header.Get("Authorization"))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"user":%q,"auth":%t}`, r.URL.Query().Get("user"), r.Header.Get("Authorization") == "Bearer tok-123456")
		}))
		defer srv.Close()
		cred, err := e.vault.Create(context.Background(), e.tenant, e.project, "api-"+uuid.NewString()[:8], "httpBearer", map[string]any{"token": "tok-123456"})
		if err != nil {
			t.Fatal(err)
		}
		httpNode := func(path string) string {
			return fmt.Sprintf(`{"id":"h","name":"h","type":"http.request@1","params":{"url":"%s%s?user={{ json.name }}"},"credentials":{"auth":{"id":%q}},"settings":{}}`, srv.URL, path, cred.ID)
		}
		w, v := e.deploy(wf(trigger+","+httpNode("/ok"), conn("t", "main", "h", "main")))
		id := e.start(w, v, `[{"name":"ada"},{"name":"bob"}]`)
		if ex := e.wait(id); ex.Status != "succeeded" {
			t.Fatalf("status %s %s", ex.Status, e.nodeRun(id, "h").Error)
		}
		out := e.output(id, "h", "main")
		if len(out) != 2 || out[1]["body"].(map[string]any)["user"] != "bob" || out[1]["body"].(map[string]any)["auth"] != true {
			t.Fatalf("got %v", out)
		}

		w, v = e.deploy(wf(trigger+","+httpNode("/leak"), conn("t", "main", "h", "main")))
		id = e.start(w, v, `{"name":"ada"}`)
		ex := e.wait(id)
		nr := e.nodeRun(id, "h")
		if ex.Status != "failed" || strings.Contains(string(nr.Error), "tok-123456") || !strings.Contains(string(nr.Error), "[redacted]") {
			t.Fatalf("status %s error %s", ex.Status, nr.Error)
		}
	})

	t.Run("credential of another project is not usable", func(t *testing.T) {
		other := storetest.Project(t, e.st, e.tenant, "other-"+uuid.NewString()[:8])
		cred, err := e.vault.Create(context.Background(), e.tenant, other, "foreign", "httpBearer", map[string]any{"token": "zzzzzz"})
		if err != nil {
			t.Fatal(err)
		}
		w, v := e.deploy(wf(trigger+fmt.Sprintf(`,{"id":"h","name":"h","type":"http.request@1","params":{"url":"http://127.0.0.1:1/"},"credentials":{"auth":{"id":%q}},"settings":{}}`, cred.ID), conn("t", "main", "h", "main")))
		id := e.start(w, v, `{}`)
		ex := e.wait(id)
		if nr := e.nodeRun(id, "h"); ex.Status != "failed" || !strings.Contains(string(nr.Error), "not found") {
			t.Fatalf("status %s error %s", ex.Status, nr.Error)
		}
	})

	t.Run("invalid input is rejected", func(t *testing.T) {
		w, v := e.deploy(wf(trigger, ""))
		if _, err := e.engine.Start(context.Background(), runner.StartRequest{TenantID: e.tenant, WorkflowID: w, VersionID: v, Input: json.RawMessage(`[1,2]`)}); !errors.Is(err, runner.ErrInvalidInput) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestCrashRecoveryAndConcurrency(t *testing.T) {
	// A pool as small as on a 2-CPU CI runner: listeners must not use pool
	// connections, or 4 workers starve everything else (regression).
	st := storetest.Setup(t, store.WithMaxConns(4))

	t.Run("work of a crashed worker is finished by another", func(t *testing.T) {
		e := newEnv(t, st, 0, runner.WorkerConfig{}) // no workers yet: we play the crashed one
		w, v := e.deploy(wf(trigger+","+node("a", "core.noop@1", "", ""), conn("t", "main", "a", "main")))
		id := e.start(w, v, `{"x":1}`)
		if c, err := st.ClaimNodeRuns(context.Background(), "crashed", 1, 200*time.Millisecond, 10, uuid.Nil); err != nil || len(c) != 1 {
			t.Fatalf("claim: %v %v", c, err)
		}
		// The crashed worker never completes. A sweeper (in env) requeues the
		// run after the lease expires, and a fresh worker finishes it.
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			_ = runner.NewWorker(e.engine, runner.WorkerConfig{ID: "rescuer", PollInterval: 50 * time.Millisecond}, log).Run(ctx)
		}()
		if ex := e.wait(id); ex.Status != "succeeded" {
			t.Fatalf("status %s", ex.Status)
		}
		if nr := e.nodeRun(id, "a"); nr.CrashAttempt != 1 {
			t.Errorf("crash attempts = %d, want 1", nr.CrashAttempt)
		}
	})

	t.Run("many executions on several workers", func(t *testing.T) {
		e := newEnv(t, st, 4, runner.WorkerConfig{Concurrency: 4, PollInterval: 100 * time.Millisecond})
		w, v := e.deploy(wf(strings.Join([]string{trigger,
			node("a", "core.noop@1", "", ""), node("b", "core.set@1", `{"fields":{"b":1}}`, ""), node("m", "core.merge@1", "", "")}, ","),
			strings.Join([]string{conn("t", "main", "a", "main"), conn("t", "main", "b", "main"),
				conn("a", "main", "m", "input1"), conn("b", "main", "m", "input2")}, ",")))
		ids := make([]uuid.UUID, 30)
		for i := range ids {
			ids[i] = e.start(w, v, fmt.Sprintf(`{"n":%d}`, i))
		}
		for _, id := range ids {
			if ex := e.wait(id); ex.Status != "succeeded" {
				t.Fatalf("execution %s: %s", id, ex.Status)
			}
			if out := e.output(id, "m", "main"); len(out) != 2 {
				t.Fatalf("merge emitted %d items", len(out))
			}
		}
	})
}

func TestRetryFromNode(t *testing.T) {
	st := storetest.Setup(t)
	e := newEnv(t, st, 2, runner.WorkerConfig{Lease: time.Second, PollInterval: 100 * time.Millisecond})
	ctx := context.Background()

	// t → a (set) → g (gate) → c (set); t → b (set): b is independent of g.
	w, v := e.deploy(wf(strings.Join([]string{trigger,
		node("a", "core.set@1", `{"fields":{"a":1}}`, ""), node("g", "test.gate@1", "", ""),
		node("c", "core.set@1", `{"fields":{"c":1}}`, ""), node("b", "core.set@1", `{"fields":{"b":1}}`, "")}, ","),
		strings.Join([]string{conn("t", "main", "a", "main"), conn("a", "main", "g", "main"),
			conn("g", "main", "c", "main"), conn("t", "main", "b", "main")}, ",")))
	copied := func(id uuid.UUID, nodeID string) bool {
		t.Helper()
		return e.nodeRun(id, nodeID).OutputSource.Valid
	}

	e.gate.Store(false)
	orig := e.start(w, v, `{"x":1}`)
	if ex := e.wait(orig); ex.Status != "failed" {
		t.Fatalf("original: status %s", ex.Status)
	}

	t.Run("a running execution cannot be retried", func(t *testing.T) {
		bw, bv := e.deploy(wf(trigger+","+node("blk", "test.block@1", "", ""), conn("t", "main", "blk", "main")))
		id := e.start(bw, bv, `{}`)
		if _, err := e.engine.Retry(ctx, e.tenant, id, "blk"); !errors.Is(err, store.ErrExecutionRunning) {
			t.Errorf("err = %v, want ErrExecutionRunning", err)
		}
		if err := e.engine.Cancel(ctx, e.tenant, id); err != nil {
			t.Fatal(err)
		}
		e.wait(id)
	})

	t.Run("triggers and unknown nodes are rejected", func(t *testing.T) {
		for _, n := range []string{"t", "nope"} {
			if _, err := e.engine.Retry(ctx, e.tenant, orig, n); !errors.Is(err, runner.ErrRetryNode) {
				t.Errorf("%s: err = %v, want ErrRetryNode", n, err)
			}
		}
	})

	var retry uuid.UUID
	t.Run("retry from the failed node after the fix", func(t *testing.T) {
		e.gate.Store(true)
		var err error
		if retry, err = e.engine.Retry(ctx, e.tenant, orig, "g"); err != nil {
			t.Fatal(err)
		}
		ex := e.wait(retry)
		if ex.Status != "succeeded" || ex.Mode != "retry" || ex.RetryOf.Bytes != orig || ex.VersionID != v {
			t.Fatalf("retry: status %s mode %s retryOf %v version %s", ex.Status, ex.Mode, ex.RetryOf, ex.VersionID)
		}
		for n, want := range map[string]bool{"t": true, "a": true, "b": true, "g": false, "c": false} {
			if got := copied(retry, n); got != want {
				t.Errorf("%s copied = %v, want %v", n, got, want)
			}
		}
		if src := e.nodeRun(retry, "a").OutputSource.Bytes; src != e.nodeRun(orig, "a").ID {
			t.Errorf("a output_source %v does not point at the original run", src)
		}
		if out := e.output(retry, "c", "main"); len(out) != 1 || out[0]["a"] == nil || out[0]["c"] == nil || out[0]["x"] == nil {
			t.Errorf("c emitted %v", out)
		}
		if out := e.output(retry, "b", "main"); len(out) != 1 || out[0]["b"] == nil {
			t.Errorf("copied b output %v", out)
		}
		if ex, _ := e.st.Execution(ctx, e.tenant, orig); ex.Status != "failed" {
			t.Errorf("original changed to %s", ex.Status)
		}
	})

	t.Run("retry of a retry points at the first outputs", func(t *testing.T) {
		again, err := e.engine.Retry(ctx, e.tenant, retry, "c")
		if err != nil {
			t.Fatal(err)
		}
		if ex := e.wait(again); ex.Status != "succeeded" {
			t.Fatalf("status %s", ex.Status)
		}
		if src := e.nodeRun(again, "a").OutputSource.Bytes; src != e.nodeRun(orig, "a").ID {
			t.Errorf("a output_source %v, want the run of the first execution", src)
		}
		if src := e.nodeRun(again, "g").OutputSource.Bytes; src != e.nodeRun(retry, "g").ID {
			t.Errorf("g output_source %v, want the run of the retry", src)
		}
		if copied(again, "c") {
			t.Error("c was copied instead of rerun")
		}
	})

	t.Run("loops: retry from the loop node, not from its body", func(t *testing.T) {
		lw, lv := e.deploy(wf(strings.Join([]string{trigger,
			node("split", "core.splitOut@1", `{"field":"orders"}`, ""),
			node("loop", "core.loop@1", `{"batchSize":1}`, ""),
			node("mark", "core.set@1", `{"fields":{"processed":true}}`, ""),
			node("agg", "core.aggregate@1", `{"field":"orders"}`, "")}, ","),
			strings.Join([]string{conn("t", "main", "split", "main"), conn("split", "main", "loop", "main"),
				conn("loop", "loop", "mark", "main"), conn("mark", "main", "loop", "continue"),
				conn("loop", "done", "agg", "main")}, ",")))
		id := e.start(lw, lv, `{"orders":[{"id":1},{"id":2}]}`)
		if ex := e.wait(id); ex.Status != "succeeded" {
			t.Fatalf("status %s", ex.Status)
		}
		if _, err := e.engine.Retry(ctx, e.tenant, id, "mark"); !errors.Is(err, runner.ErrRetryNode) {
			t.Errorf("body node: err = %v, want ErrRetryNode", err)
		}
		r, err := e.engine.Retry(ctx, e.tenant, id, "loop")
		if err != nil {
			t.Fatal(err)
		}
		if ex := e.wait(r); ex.Status != "succeeded" {
			t.Fatalf("retry status %s", ex.Status)
		}
		if out := e.output(r, "agg", "main"); len(out) != 1 || len(out[0]["orders"].([]any)) != 2 {
			t.Errorf("agg emitted %v", out)
		}
		if !copied(r, "split") || copied(r, "agg") {
			t.Error("split must be copied, agg rerun")
		}
	})
}

func TestTracing(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(sdktrace.NewTracerProvider()) })

	st := storetest.Setup(t)
	e := newEnv(t, st, 1, runner.WorkerConfig{PollInterval: 100 * time.Millisecond})
	w, v := e.deploy(wf(trigger+","+node("s", "core.set@1", `{"fields":{"ok":true}}`, "")+","+node("x", "test.fail@1", "", ""),
		conn("t", "main", "s", "main")+","+conn("s", "main", "x", "main")))

	// A request span (as otelhttp would create) parents the execution.
	ctx, req := otel.Tracer("test").Start(context.Background(), "POST /v1/workflows/{id}/executions")
	id, err := e.engine.Start(ctx, runner.StartRequest{TenantID: e.tenant, WorkflowID: w, VersionID: v, Input: json.RawMessage(`{}`)})
	req.End()
	if err != nil {
		t.Fatal(err)
	}
	ex := e.wait(id)
	if !ex.Traceparent.Valid || !strings.Contains(ex.Traceparent.String, req.SpanContext().TraceID().String()) {
		t.Fatalf("traceparent %v, want trace %s", ex.Traceparent, req.SpanContext().TraceID())
	}

	traceID := req.SpanContext().TraceID()
	spans := map[string]sdktrace.ReadOnlySpan{}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && len(spans) < 3 {
		for _, s := range rec.Ended() {
			if s.SpanContext().TraceID() == traceID {
				spans[s.Name()] = s
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	start, set, fail := spans["execution.start"], spans["node core.set@1"], spans["node test.fail@1"]
	if start == nil || set == nil || fail == nil {
		t.Fatalf("spans in the execution's trace: %v", slices.Collect(maps.Keys(spans)))
	}
	if start.Parent().SpanID() != req.SpanContext().SpanID() || set.Parent().SpanID() != start.SpanContext().SpanID() {
		t.Error("execution.start must be a child of the request, node spans children of execution.start")
	}
	attrs := func(s sdktrace.ReadOnlySpan) map[attribute.Key]attribute.Value {
		m := map[attribute.Key]attribute.Value{}
		for _, a := range s.Attributes() {
			m[a.Key] = a.Value
		}
		return m
	}
	if a := attrs(set); a["cocon.node_run.outcome"].AsString() != runner.OutcomeSucceeded || a["cocon.items.out"].AsInt64() != 1 ||
		a["cocon.execution.id"].AsString() != id.String() {
		t.Errorf("set span attributes %v", a)
	}
	if fail.Status().Code.String() != "Error" || attrs(fail)["cocon.node_run.outcome"].AsString() != runner.OutcomeFailed {
		t.Errorf("fail span status %v", fail.Status())
	}
}

// canonical re-encodes JSON with sorted keys.
func canonical(t *testing.T, b []byte) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	out, _ := json.Marshal(v)
	return string(out)
}
