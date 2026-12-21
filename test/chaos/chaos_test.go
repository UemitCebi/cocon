//go:build chaos

// Package chaos runs real cocon processes against Postgres and kills, pauses
// and replaces them mid-run (ENGINE.md §11). Run with `task test:chaos`
// (go test -tags chaos ./test/chaos/); it needs Docker.
package chaos

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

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
)

const (
	lease         = 1500 * time.Millisecond
	sweepInterval = 300 * time.Millisecond
)

var binary string // built once in TestMain

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "cocon-chaos")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binary = filepath.Join(dir, "cocon")
	build := exec.CommandContext(context.Background(), "go", "build", "-o", binary, "cocon.xebi.io/cmd/cocon")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build cocon:", err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// --- harness ----------------------------------------------------------------

type env struct {
	t       *testing.T
	st      *store.Store
	dbURL   string
	engine  *runner.Engine
	tenant  uuid.UUID
	project uuid.UUID
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, url := storetest.SetupURL(t)
	policy := netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	reg := registry.New().Register(core.All()...).
		Register(httpnode.New(netguard.NewClient(policy, netguard.Options{})), codenode.New())
	e := &env{t: t, st: st, dbURL: url, engine: runner.New(st, reg, nil)}
	e.tenant = storetest.Tenant(t, st, "chaos")
	e.project = storetest.Project(t, st, e.tenant, "p")
	e.proc("scheduler", "scheduler") // the sweeper runs for the whole test
	return e
}

// proc is a running `cocon serve` process.
type proc struct {
	name string
	cmd  *exec.Cmd
	out  *syncBuffer
	done chan struct{}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// proc starts `cocon serve --role=<role>` with worker ID name.
func (e *env) proc(name, role string) *proc {
	e.t.Helper()
	cmd := exec.CommandContext(context.Background(), binary, "serve", "--role="+role)
	cmd.Env = append(os.Environ(),
		"COCON_DATABASE_URL="+e.dbURL,
		"COCON_WORKER_ID="+name,
		"COCON_WORKER_LEASE="+lease.String(),
		"COCON_SWEEP_INTERVAL="+sweepInterval.String(),
		"COCON_WORKER_CONCURRENCY=8",
		"COCON_HTTP_ALLOWED_CIDRS=127.0.0.0/8",
		"COCON_METRICS_ADDR=off",
		"COCON_LOG_FORMAT=text",
		"COCON_LOG_LEVEL=debug",
		"OTEL_SDK_DISABLED=true",
	)
	p := &proc{name: name, cmd: cmd, out: &syncBuffer{}, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = p.out, p.out
	if err := cmd.Start(); err != nil {
		e.t.Fatalf("start %s: %v", name, err)
	}
	go func() { _ = cmd.Wait(); close(p.done) }()
	e.t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGCONT) // in case it was paused
		_ = cmd.Process.Kill()
		<-p.done
		if e.t.Failed() {
			e.t.Logf("--- output of %s ---\n%s", name, p.out.String())
		}
	})
	return p
}

func (p *proc) signal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		t.Fatalf("%s %s: %v", sig, p.name, err)
	}
	if sig == syscall.SIGKILL {
		<-p.done
	}
}

func (e *env) deploy(def string) (uuid.UUID, string) {
	e.t.Helper()
	d, err := workflow.Parse([]byte(def))
	if err != nil {
		e.t.Fatal(err)
	}
	wf := uuid.Must(uuid.NewV7())
	ctx := context.Background()
	if err := e.st.CreateWorkflow(ctx, e.tenant, e.project, wf, d.Name); err != nil {
		e.t.Fatal(err)
	}
	v, err := e.st.SaveVersion(ctx, e.tenant, wf, d, store.VersionPublished, "", "")
	if err != nil {
		e.t.Fatal(err)
	}
	return wf, v
}

func (e *env) start(wf uuid.UUID, v string) uuid.UUID {
	e.t.Helper()
	id, err := e.engine.Start(context.Background(), runner.StartRequest{TenantID: e.tenant, WorkflowID: wf, VersionID: v, Input: json.RawMessage(`{"n":1}`)})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) execution(id uuid.UUID) sqlcgen.Execution {
	e.t.Helper()
	ex, err := e.st.Execution(context.Background(), e.tenant, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return ex
}

// nodeRun returns the run of node in the root scope (ok false if none yet).
func (e *env) nodeRun(id uuid.UUID, node string) (sqlcgen.NodeRun, bool) {
	e.t.Helper()
	nr, err := e.st.NodeRunByKey(context.Background(), e.tenant, id, node, "")
	if err != nil {
		return sqlcgen.NodeRun{}, false
	}
	return nr, true
}

func (e *env) waitFor(what string, timeout time.Duration, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatalf("timed out after %s waiting for %s", timeout, what)
}

func (e *env) waitFinished(id uuid.UUID, timeout time.Duration) sqlcgen.Execution {
	e.t.Helper()
	var ex sqlcgen.Execution
	e.waitFor("execution "+id.String()+" to finish", timeout, func() bool {
		ex = e.execution(id)
		return ex.Status != "running"
	})
	return ex
}

// waitRunning waits until node runs on worker.
func (e *env) waitRunning(id uuid.UUID, node, worker string) {
	e.t.Helper()
	e.waitFor(node+" running on "+worker, 15*time.Second, func() bool {
		nr, ok := e.nodeRun(id, node)
		return ok && nr.Status == "running" && nr.WorkerID.String == worker
	})
}

func wf(nodes []string, conns ...string) string {
	return `{"schemaVersion":2,"name":"chaos","settings":{},"nodes":[` + strings.Join(nodes, ",") + `],"connections":[` + strings.Join(conns, ",") + `]}`
}

func node(id, typ, params string) string {
	if params == "" {
		params = "{}"
	}
	return fmt.Sprintf(`{"id":%q,"name":%q,"type":%q,"params":%s,"settings":{}}`, id, id, typ, params)
}

func conn(from, fromPort, to, toPort string) string {
	return fmt.Sprintf(`{"from":%q,"fromPort":%q,"to":%q,"toPort":%q}`, from, fromPort, to, toPort)
}

const trigger = `{"id":"t","name":"t","type":"core.manualTrigger@1","settings":{}}`

// --- scenarios --------------------------------------------------------------

func TestKillIdempotentNodeMidRun(t *testing.T) {
	e := newEnv(t)
	w, v := e.deploy(wf([]string{trigger, node("wait", "core.wait@1", `{"seconds":2}`), node("end", "core.set@1", `{"fields":{"done":true}}`)},
		conn("t", "main", "wait", "main"), conn("wait", "main", "end", "main")))
	a := e.proc("worker-a", "worker")
	id := e.start(w, v)
	e.waitRunning(id, "wait", "worker-a")

	a.signal(t, syscall.SIGKILL)
	e.proc("worker-b", "worker")

	if ex := e.waitFinished(id, 20*time.Second); ex.Status != "succeeded" {
		t.Fatalf("status %s error %s", ex.Status, ex.Error)
	}
	nr, _ := e.nodeRun(id, "wait")
	if nr.CrashAttempt != 1 || nr.WorkerID.String != "worker-b" {
		t.Errorf("wait: crash attempts %d, worker %q; want 1 and worker-b", nr.CrashAttempt, nr.WorkerID.String)
	}
	// The API's node run summary reports the takeover.
	runs, err := e.st.NodeRuns(context.Background(), e.tenant, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if want := map[string]int{"wait": 1}[r.NodeID]; r.CrashRecoveries != want {
			t.Errorf("%s: crashRecoveries %d, want %d", r.NodeID, r.CrashRecoveries, want)
		}
	}
}

func TestKillNonIdempotentNodeThenRetry(t *testing.T) {
	e := newEnv(t)
	var hits atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // lets the server notice the disconnect
		if hits.Add(1) == 1 {
			select { // the first call hangs until its worker dies
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		_, _ = io.WriteString(w, `{"charged":true}`)
	}))
	defer srv.Close()
	defer close(release)

	w, v := e.deploy(wf([]string{trigger, node("charge", "http.request@1", fmt.Sprintf(`{"method":"POST","url":%q,"body":{"amount":1}}`, srv.URL)),
		node("end", "core.set@1", `{"fields":{"done":true}}`)},
		conn("t", "main", "charge", "main"), conn("charge", "main", "end", "main")))
	a := e.proc("worker-a", "worker")
	id := e.start(w, v)
	e.waitRunning(id, "charge", "worker-a")
	e.waitFor("the request to arrive", 10*time.Second, func() bool { return hits.Load() == 1 })

	a.signal(t, syscall.SIGKILL)
	ex := e.waitFinished(id, 20*time.Second)
	nr, _ := e.nodeRun(id, "charge")
	if ex.Status != "failed" || nr.Status != "interrupted" || !strings.Contains(string(nr.Error), `"interrupted"`) {
		t.Fatalf("execution %s, charge %s (%s): a non-idempotent node must not run twice by itself", ex.Status, nr.Status, nr.Error)
	}
	if hits.Load() != 1 {
		t.Fatalf("the request was sent %d times", hits.Load())
	}

	// The user decides to run it again (ENGINE.md E3).
	e.proc("worker-b", "worker")
	retry, err := e.engine.Retry(context.Background(), e.tenant, id, "charge")
	if err != nil {
		t.Fatal(err)
	}
	if rex := e.waitFinished(retry, 20*time.Second); rex.Status != "succeeded" {
		t.Fatalf("retry status %s error %s", rex.Status, rex.Error)
	}
	if hits.Load() != 2 {
		t.Errorf("requests %d, want 2", hits.Load())
	}
}

func TestPausedWorkerLosesLease(t *testing.T) {
	e := newEnv(t)
	w, v := e.deploy(wf([]string{trigger, node("wait", "core.wait@1", `{"seconds":1}`), node("end", "core.set@1", `{"fields":{"done":true}}`)},
		conn("t", "main", "wait", "main"), conn("wait", "main", "end", "main")))
	a := e.proc("worker-a", "worker")
	id := e.start(w, v)
	e.waitRunning(id, "wait", "worker-a")

	a.signal(t, syscall.SIGSTOP) // a long GC pause, a frozen VM, …
	e.proc("worker-b", "worker")
	if ex := e.waitFinished(id, 20*time.Second); ex.Status != "succeeded" {
		t.Fatalf("status %s error %s", ex.Status, ex.Error)
	}
	if nr, _ := e.nodeRun(id, "wait"); nr.WorkerID.String != "worker-b" {
		t.Errorf("wait completed by %q, want worker-b", nr.WorkerID.String)
	}

	// The paused worker wakes up, finishes its copy and must be fenced off.
	a.signal(t, syscall.SIGCONT)
	e.waitFor("worker-a to discard its result", 10*time.Second, func() bool {
		return strings.Contains(a.out.String(), "lease lost; result discarded")
	})
	if ex := e.execution(id); ex.Status != "succeeded" {
		t.Errorf("status changed to %s", ex.Status)
	}
}

func TestMergeUnderConcurrencyAndCrashes(t *testing.T) {
	e := newEnv(t)
	// Two branches finish at nearly the same time on different workers and
	// both try to plan the Merge.
	w, v := e.deploy(wf([]string{trigger,
		node("a", "core.set@1", `{"fields":{"branch":"a"}}`), node("b", "core.set@1", `{"fields":{"branch":"b"}}`),
		node("slow", "core.wait@1", `{"seconds":0.3}`),
		node("m", "core.merge@1", ""), node("end", "core.noop@1", "")},
		conn("t", "main", "a", "main"), conn("t", "main", "b", "main"), conn("b", "main", "slow", "main"),
		conn("a", "main", "m", "input1"), conn("slow", "main", "m", "input2"), conn("m", "main", "end", "main")))
	workers := []*proc{e.proc("w1", "worker"), e.proc("w2", "worker"), e.proc("w3", "worker")}

	ids := make([]uuid.UUID, 60)
	for i := range ids {
		ids[i] = e.start(w, v)
	}
	time.Sleep(500 * time.Millisecond)
	workers[0].signal(t, syscall.SIGKILL)
	e.proc("w4", "worker")
	time.Sleep(500 * time.Millisecond)
	workers[1].signal(t, syscall.SIGKILL)

	for _, id := range ids {
		if ex := e.waitFinished(id, 30*time.Second); ex.Status != "succeeded" {
			t.Fatalf("execution %s: %s %s", id, ex.Status, ex.Error)
		}
		runs, err := e.st.NodeRuns(context.Background(), e.tenant, id)
		if err != nil {
			t.Fatal(err)
		}
		count := map[string]int{}
		for _, r := range runs {
			count[r.NodeID]++
			if r.NodeID == "m" && r.ItemCounts["main"] != 2 {
				t.Errorf("execution %s: merge emitted %d items, want 2", id, r.ItemCounts["main"])
			}
		}
		if count["m"] != 1 || count["end"] != 1 {
			t.Errorf("execution %s: runs per node %v (merge and end must run exactly once)", id, count)
		}
	}
}
