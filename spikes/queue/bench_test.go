package queue

import (
	"context"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
)

// Workload: 2,000 executions of a 5-node chain = 10,000 node runs, across 10
// tenants. Every completion runs the planner and enqueues the successor in the
// same transaction, i.e. the real engine's commit path minus payload storage.
const (
	benchExecutions = 2000
	benchChainLen   = 5
	benchTenants    = 10
)

func needBench(t *testing.T) {
	if os.Getenv("SPIKE_BENCH") == "" {
		t.Skip("set SPIKE_BENCH=1 to run throughput/latency measurements")
	}
}

func TestThroughputOwnQueue(t *testing.T) {
	needBench(t)
	for _, conc := range []int{1, 4, 16} {
		t.Run(strconv.Itoa(conc)+" workers", func(t *testing.T) {
			e := newEnv(t, "", int32(conc+4))
			ctx := context.Background()
			q := &Queue{Pool: e.app, Graph: Chain(benchChainLen)}
			tenants := make([]uuid.UUID, benchTenants)
			for i := range tenants {
				tenants[i] = uuid.New()
			}
			for i := 0; i < benchExecutions; i++ {
				if _, err := q.StartExecution(ctx, tenants[i%benchTenants]); err != nil {
					t.Fatal(err)
				}
			}

			var seen sync.Map
			var dup atomic.Int32
			wctx, cancel := context.WithCancel(ctx)
			w := &Worker{Q: q, ID: "bench", Concurrency: conc, Lease: time.Minute, Poll: 100 * time.Millisecond, UseNotify: true,
				Handle: func(_ context.Context, c Claim) error {
					if _, loaded := seen.LoadOrStore(c.ID, true); loaded {
						dup.Add(1)
					}
					return nil
				},
				OnError: func(err error) { t.Error(err) }}
			start := time.Now()
			runDone := make(chan struct{})
			go func() { _ = w.Run(wctx); close(runDone) }()
			waitFor(t, e, "SELECT count(*) FROM executions WHERE status = 'succeeded'", benchExecutions, 5*time.Minute)
			elapsed := time.Since(start)
			cancel()
			<-runDone

			total := benchExecutions * benchChainLen
			n := 0
			seen.Range(func(_, _ any) bool { n++; return true })
			if n != total || dup.Load() != 0 {
				t.Fatalf("executed %d distinct node runs (want %d), %d duplicates", n, total, dup.Load())
			}
			t.Logf("own queue, concurrency %2d: %d node runs in %v = %.0f node runs/s",
				conc, total, elapsed.Round(time.Millisecond), float64(total)/elapsed.Seconds())
		})
	}
}

// Enqueue→start latency for a single runnable node on an idle worker.
func TestLatencyOwnQueue(t *testing.T) {
	needBench(t)
	for _, notify := range []bool{true, false} {
		name := "LISTEN/NOTIFY + 1s poll"
		if !notify {
			name = "poll only (1s)"
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, "", 8)
			ctx := context.Background()
			q := &Queue{Pool: e.app, Graph: Chain(1)}
			wctx, cancel := context.WithCancel(ctx)
			defer cancel()
			w := &Worker{Q: q, ID: "lat", Concurrency: 4, Lease: time.Minute, Poll: time.Second, UseNotify: notify,
				Handle: func(context.Context, Claim) error { return nil }, OnError: func(err error) { t.Error(err) }}
			go func() { _ = w.Run(wctx) }()
			time.Sleep(200 * time.Millisecond)
			const samples = 50
			for i := 0; i < samples; i++ {
				if _, err := q.StartExecution(ctx, uuid.New()); err != nil {
					t.Fatal(err)
				}
				time.Sleep(37 * time.Millisecond) // spread arrivals across the poll interval
			}
			waitFor(t, e, "SELECT count(*) FROM executions WHERE status = 'succeeded'", samples, time.Minute)
			rows, err := e.owner.Query(ctx, "SELECT extract(epoch FROM started_at - created_at) * 1000 FROM node_runs")
			if err != nil {
				t.Fatal(err)
			}
			ms, err := pgx.CollectRows(rows, pgx.RowTo[float64])
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(ms)
			t.Logf("%s: enqueue→start p50=%.1fms p95=%.1fms max=%.1fms (n=%d)", name, pct(ms, 50), pct(ms, 95), ms[len(ms)-1], len(ms))
		})
	}
}

// --- River comparison: same workload, chains continued transactionally. ---

type chainArgs struct {
	Exec int `json:"exec"`
	Step int `json:"step"`
}

func (chainArgs) Kind() string { return "chain" }

type chainWorker struct {
	river.WorkerDefaults[chainArgs]
	env  *env
	seen *sync.Map
	dup  *atomic.Int32
	done *atomic.Int32
}

func (w *chainWorker) Work(ctx context.Context, job *river.Job[chainArgs]) error {
	if _, loaded := w.seen.LoadOrStore(job.ID, true); loaded {
		w.dup.Add(1)
	}
	if job.Args.Step+1 >= benchChainLen {
		w.done.Add(1)
		return nil
	}
	return pgx.BeginFunc(ctx, w.env.owner, func(tx pgx.Tx) error {
		client := river.ClientFromContext[pgx.Tx](ctx)
		if _, err := client.InsertTx(ctx, tx, chainArgs{Exec: job.Args.Exec, Step: job.Args.Step + 1}, nil); err != nil {
			return err
		}
		_, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job)
		return err
	})
}

func TestThroughputRiver(t *testing.T) {
	needBench(t)
	for _, conc := range []int{1, 4, 16} {
		t.Run(strconv.Itoa(conc)+" workers", func(t *testing.T) {
			e := newEnv(t, "", 4)
			ctx := context.Background()
			drv := riverpgxv5.New(e.owner)
			mig, err := rivermigrate.New(drv, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := mig.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
				t.Fatal(err)
			}
			var seen sync.Map
			var dup, done atomic.Int32
			workers := river.NewWorkers()
			river.AddWorker(workers, &chainWorker{env: e, seen: &seen, dup: &dup, done: &done})
			client, err := river.NewClient(drv, &river.Config{
				Queues:        map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: conc}},
				Workers:       workers,
				FetchCooldown: 5 * time.Millisecond,
			})
			if err != nil {
				t.Fatal(err)
			}
			params := make([]river.InsertManyParams, benchExecutions)
			for i := range params {
				params[i] = river.InsertManyParams{Args: chainArgs{Exec: i}}
			}
			if _, err := client.InsertMany(ctx, params); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if err := client.Start(ctx); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Minute)
			for done.Load() < benchExecutions {
				if time.Now().After(deadline) {
					t.Fatalf("timeout: %d chains done", done.Load())
				}
				time.Sleep(10 * time.Millisecond)
			}
			elapsed := time.Since(start)
			_ = client.Stop(ctx)
			total := benchExecutions * benchChainLen
			if dup.Load() != 0 {
				t.Fatalf("%d duplicate executions", dup.Load())
			}
			t.Logf("river,     concurrency %2d: %d jobs in %v = %.0f jobs/s",
				conc, total, elapsed.Round(time.Millisecond), float64(total)/elapsed.Seconds())
		})
	}
}

func waitFor(t *testing.T, e *env, sql string, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for e.count(t, sql) < want {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %q to reach %d (now %d)", sql, want, e.count(t, sql))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func pct(sorted []float64, p int) float64 {
	return sorted[(len(sorted)-1)*p/100]
}
