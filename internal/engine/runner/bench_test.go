package runner_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
)

// Benchmarks run real workers against Postgres in a container (ENGINE.md §11).
// They are not gated in CI; run `task bench` and compare with
// docs/reference/benchmarks.md. One b.N iteration is one execution.

// chain returns t → n1 → … → n<k> (no-op nodes).
func chain(k int) string {
	nodes, conns := []string{trigger}, []string{}
	prev := "t"
	for i := 1; i <= k; i++ {
		id := fmt.Sprintf("n%d", i)
		nodes = append(nodes, node(id, "core.noop@1", "", ""))
		conns = append(conns, conn(prev, "main", id, "main"))
		prev = id
	}
	return wf(strings.Join(nodes, ","), strings.Join(conns, ","))
}

// fanOut returns t → n1 … n<k> in parallel (no-op nodes).
func fanOut(k int) string {
	nodes, conns := []string{trigger}, []string{}
	for i := 1; i <= k; i++ {
		id := fmt.Sprintf("n%d", i)
		nodes = append(nodes, node(id, "core.noop@1", "", ""))
		conns = append(conns, conn("t", "main", id, "main"))
	}
	return wf(strings.Join(nodes, ","), strings.Join(conns, ","))
}

// runAll queues b.N executions, then starts the workers and measures until
// all executions have finished: only processing is timed, not the producer.
// It reports node runs per second and the wall time per node run.
func runAll(b *testing.B, e *env, w uuid.UUID, v string, nodesPerExecution, workers int, cfg runner.WorkerConfig) {
	b.Helper()
	b.StopTimer()
	e.timeout = 5 * time.Minute // FIFO: the first execution finishes near the end
	ids := make([]uuid.UUID, b.N)
	for i := range ids {
		ids[i] = e.start(w, v, `{"n":1}`)
	}
	b.StartTimer()
	start := time.Now()
	e.addWorkers(workers, cfg)
	for _, id := range ids {
		if ex := e.wait(id); ex.Status != "succeeded" {
			b.Fatalf("execution %s: %s", id, ex.Status)
		}
	}
	elapsed := time.Since(start)
	b.StopTimer()
	e.stop()
	runs := float64(b.N * nodesPerExecution)
	b.ReportMetric(runs/elapsed.Seconds(), "node-runs/s")
	b.ReportMetric(float64(elapsed.Microseconds())/runs, "µs/node-run")
}

// BenchmarkNodeOverhead measures the engine's cost per node run on one worker
// with one slot: claim, load context, execute a no-op, commit outputs, plan
// the successor, wake up via LISTEN. A chain makes every run wait for the
// previous one.
func BenchmarkNodeOverhead(b *testing.B) {
	st := storetest.Setup(b)
	const k = 10
	b.ResetTimer()
	cfg := runner.WorkerConfig{Concurrency: 1, PollInterval: time.Second}
	e := newEnv(b, st, 0, cfg)
	w, v := e.deploy(chain(k))
	runAll(b, e, w, v, k, 1, cfg)
}

// BenchmarkClaimThroughput measures node runs per second with N workers of
// 4 slots each, on executions that fan out to 8 independent nodes.
func BenchmarkClaimThroughput(b *testing.B) {
	st := storetest.Setup(b, store.WithMaxConns(64))
	const k = 8
	for _, workers := range []int{1, 2, 4, 8} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			cfg := runner.WorkerConfig{Concurrency: 4, PollInterval: time.Second, TenantCap: 1000}
			e := newEnv(b, st, 0, cfg)
			w, v := e.deploy(fanOut(k))
			runAll(b, e, w, v, k, workers, cfg)
		})
	}
}
