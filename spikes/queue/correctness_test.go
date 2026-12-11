package queue

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func claimOne(t *testing.T, q *Queue, lease time.Duration) Claim {
	t.Helper()
	cs, err := q.ClaimBatch(context.Background(), "test", 1, lease)
	if err != nil || len(cs) != 1 {
		t.Fatalf("claim: %v (%d claims)", err, len(cs))
	}
	return cs[0]
}

// A worker whose lease expired and was reclaimed must not be able to commit.
func TestFencingRejectsStaleWorker(t *testing.T) {
	e := newEnv(t, "", 8)
	ctx := context.Background()
	q := &Queue{Pool: e.app, Graph: Chain(2)}
	tenant := uuid.New()
	if _, err := q.StartExecution(ctx, tenant); err != nil {
		t.Fatal(err)
	}

	stale := claimOne(t, q, 100*time.Millisecond)
	time.Sleep(200 * time.Millisecond) // "worker crashed / paused"
	n, err := q.RequeueExpired(ctx)
	if err != nil || n != 1 {
		t.Fatalf("requeue expired: n=%d err=%v", n, err)
	}
	fresh := claimOne(t, q, time.Minute)
	if fresh.ID != stale.ID || fresh.LeaseToken == stale.LeaseToken {
		t.Fatalf("expected same run with new token")
	}

	if err := q.Complete(ctx, stale); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale commit: got %v, want ErrLeaseLost", err)
	}
	if got := e.count(t, "SELECT count(*) FROM node_runs WHERE node_id = 'n1'"); got != 0 {
		t.Fatalf("stale commit must not schedule successors, got %d", got)
	}
	if err := q.Complete(ctx, fresh); err != nil {
		t.Fatalf("fresh commit: %v", err)
	}
	if got := e.count(t, "SELECT crash_attempt FROM node_runs WHERE id = $1", fresh.ID); got != 1 {
		t.Fatalf("crash_attempt = %d, want 1", got)
	}
	if got := e.count(t, "SELECT count(*) FROM node_runs WHERE node_id = 'n1' AND status = 'queued'"); got != 1 {
		t.Fatalf("successor should be queued once, got %d", got)
	}
}

// Two branches finishing at the same time must schedule the merge exactly once.
func TestMergeScheduledExactlyOnce(t *testing.T) {
	for _, tc := range []struct {
		name     string
		noLock   bool
		wantPass bool
	}{
		{"with execution lock", false, true},
		{"without execution lock (shows the race)", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, "", 16)
			ctx := context.Background()
			q := &Queue{Pool: e.app, Graph: Diamond(), DisableExecLock: tc.noLock}
			const runs = 200
			for i := 0; i < runs; i++ {
				if _, err := q.StartExecution(ctx, uuid.New()); err != nil {
					t.Fatal(err)
				}
				a := claimOne(t, q, time.Minute)
				if err := q.Complete(ctx, a); err != nil {
					t.Fatal(err)
				}
				bc, err := q.ClaimBatch(ctx, "test", 2, time.Minute)
				if err != nil || len(bc) != 2 {
					t.Fatalf("claim B,C: %v %d", err, len(bc))
				}
				var wg sync.WaitGroup
				start := make(chan struct{})
				for _, c := range bc {
					wg.Add(1)
					go func(c Claim) {
						defer wg.Done()
						<-start
						if err := q.Complete(ctx, c); err != nil {
							t.Errorf("complete %s: %v", c.NodeID, err)
						}
					}(c)
				}
				close(start)
				wg.Wait()
				// Drain the merge node if it was scheduled.
				if cs, _ := q.ClaimBatch(ctx, "test", 1, time.Minute); len(cs) == 1 {
					if err := q.Complete(ctx, cs[0]); err != nil {
						t.Fatal(err)
					}
				}
			}
			merges := e.count(t, "SELECT count(*) FROM node_runs WHERE node_id = 'M'")
			done := e.count(t, "SELECT count(*) FROM executions WHERE status = 'succeeded'")
			t.Logf("%d executions: %d merges scheduled, %d executions succeeded", runs, merges, done)
			ok := merges == runs && done == runs
			if ok != tc.wantPass {
				t.Fatalf("merges=%d succeeded=%d of %d (expected correct=%v)", merges, done, runs, tc.wantPass)
			}
		})
	}
}

// Claiming bypasses RLS (SECURITY DEFINER), but everything afterwards must
// still be tenant-scoped.
func TestRLSAppliesAfterClaim(t *testing.T) {
	e := newEnv(t, "", 8)
	ctx := context.Background()
	q := &Queue{Pool: e.app, Graph: Chain(2)}
	tenantA, tenantB := uuid.New(), uuid.New()
	if _, err := q.StartExecution(ctx, tenantA); err != nil {
		t.Fatal(err)
	}
	c := claimOne(t, q, time.Minute)
	if c.TenantID != tenantA {
		t.Fatalf("claim returned tenant %s", c.TenantID)
	}

	forged := c
	forged.TenantID = tenantB
	if err := q.Complete(ctx, forged); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("commit under wrong tenant: got %v, want ErrLeaseLost", err)
	}
	var visible int
	err := q.inTenantCount(ctx, tenantB, &visible)
	if err != nil || visible != 0 {
		t.Fatalf("tenant B sees %d node runs (err %v)", visible, err)
	}
	if err := q.Complete(ctx, c); err != nil {
		t.Fatalf("commit under correct tenant: %v", err)
	}
	// Without tenant context the app role sees nothing.
	var n int
	if err := e.app.QueryRow(ctx, "SELECT count(*) FROM node_runs").Scan(&n); err != nil || n != 0 {
		t.Fatalf("no-tenant query saw %d rows (err %v)", n, err)
	}
}

// A crashed worker's runs are recovered by the sweeper and finished by another worker.
func TestExpiredLeaseRecovered(t *testing.T) {
	e := newEnv(t, "", 8)
	ctx := context.Background()
	q := &Queue{Pool: e.app, Graph: Chain(3)}
	if _, err := q.StartExecution(ctx, uuid.New()); err != nil {
		t.Fatal(err)
	}
	_ = claimOne(t, q, 100*time.Millisecond) // worker "dies" holding n0
	time.Sleep(150 * time.Millisecond)
	if _, err := q.RequeueExpired(ctx); err != nil {
		t.Fatal(err)
	}

	wctx, cancel := context.WithCancel(ctx)
	w := &Worker{Q: q, ID: "w2", Concurrency: 2, Lease: time.Minute, Poll: 50 * time.Millisecond, UseNotify: true,
		Handle: func(context.Context, Claim) error { return nil }, OnError: func(err error) { t.Error(err) }}
	go func() { _ = w.Run(wctx) }()
	defer cancel()
	deadline := time.Now().Add(10 * time.Second)
	for e.count(t, "SELECT count(*) FROM executions WHERE status = 'succeeded'") != 1 {
		if time.Now().After(deadline) {
			t.Fatal("execution did not finish after recovery")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (q *Queue) inTenantCount(ctx context.Context, tenant uuid.UUID, n *int) error {
	return q.inTenant(ctx, tenant, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM node_runs").Scan(n)
	})
}
