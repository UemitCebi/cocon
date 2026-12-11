// Package queue is a throwaway spike (see spikes/README.md): a Postgres job
// queue on the node_runs table as designed in docs/ENGINE.md §5, used to
// validate ADR 0005 and choose the queue implementation (ADR 0014).
package queue

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Schema is applied by the owner role before use.
//
//go:embed schema.sql
var Schema string

// ErrLeaseLost means the caller no longer owns the node run (lease expired and
// was reclaimed, or the run is not visible in the caller's tenant). The commit
// is rolled back.
var ErrLeaseLost = errors.New("queue: lease lost")

// Graph is a static DAG shared by all executions (spike simplification).
type Graph struct {
	Roots []string
	Succ  map[string][]string
	Pred  map[string][]string
}

func newGraph(edges [][2]string, roots ...string) Graph {
	g := Graph{Roots: roots, Succ: map[string][]string{}, Pred: map[string][]string{}}
	for _, e := range edges {
		g.Succ[e[0]] = append(g.Succ[e[0]], e[1])
		g.Pred[e[1]] = append(g.Pred[e[1]], e[0])
	}
	return g
}

// Chain returns n0 → n1 → … → n(n-1).
func Chain(n int) Graph {
	var edges [][2]string
	for i := 0; i+1 < n; i++ {
		edges = append(edges, [2]string{fmt.Sprintf("n%d", i), fmt.Sprintf("n%d", i+1)})
	}
	return newGraph(edges, "n0")
}

// Diamond returns A → (B, C) → M, where M waits for both branches.
func Diamond() Graph {
	return newGraph([][2]string{{"A", "B"}, {"A", "C"}, {"B", "M"}, {"C", "M"}}, "A")
}

// Queue is the engine-side API: start executions, claim and complete node runs.
type Queue struct {
	Pool  *pgxpool.Pool
	Graph Graph
	// DisableExecLock turns off the per-execution row lock in Complete, to
	// demonstrate the fan-in race it prevents.
	DisableExecLock bool
}

// Claim is a leased node run.
type Claim struct {
	ID, TenantID, ExecutionID uuid.UUID
	NodeID                    string
	LeaseToken                uuid.UUID
}

func (q *Queue) inTenant(ctx context.Context, tenant uuid.UUID, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, q.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", tenant.String()); err != nil {
			return err
		}
		return fn(tx)
	})
}

// StartExecution creates an execution and enqueues its root nodes.
func (q *Queue) StartExecution(ctx context.Context, tenant uuid.UUID) (uuid.UUID, error) {
	execID := uuid.Must(uuid.NewV7())
	err := q.inTenant(ctx, tenant, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO executions (id, tenant_id) VALUES ($1, $2)", execID, tenant); err != nil {
			return err
		}
		for _, n := range q.Graph.Roots {
			if _, err := tx.Exec(ctx,
				"INSERT INTO node_runs (id, tenant_id, execution_id, node_id, status) VALUES ($1, $2, $3, $4, 'queued')",
				uuid.Must(uuid.NewV7()), tenant, execID, n); err != nil {
				return err
			}
		}
		return nil
	})
	return execID, err
}

// ClaimBatch leases up to n queued node runs across all tenants.
func (q *Queue) ClaimBatch(ctx context.Context, worker string, n int, lease time.Duration) ([]Claim, error) {
	rows, err := q.Pool.Query(ctx,
		"SELECT id, tenant_id, execution_id, node_id, lease_token FROM claim_node_runs($1, $2, $3)", worker, n, lease)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Claim, error) {
		var c Claim
		err := r.Scan(&c.ID, &c.TenantID, &c.ExecutionID, &c.NodeID, &c.LeaseToken)
		return c, err
	})
}

// RequeueExpired is the sweeper step: requeue runs whose lease expired.
func (q *Queue) RequeueExpired(ctx context.Context) (int, error) {
	var n int
	err := q.Pool.QueryRow(ctx, "SELECT requeue_expired_node_runs()").Scan(&n)
	return n, err
}

// Complete commits a successful node run: fencing check, then the planner
// enqueues successors whose predecessors all succeeded, and finishes the
// execution when nothing is left — all in one tenant-scoped transaction.
func (q *Queue) Complete(ctx context.Context, c Claim) error {
	return q.inTenant(ctx, c.TenantID, func(tx pgx.Tx) error {
		if !q.DisableExecLock {
			var one int
			err := tx.QueryRow(ctx, "SELECT 1 FROM executions WHERE id = $1 FOR UPDATE", c.ExecutionID).Scan(&one)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrLeaseLost // not visible in this tenant
			}
			if err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE node_runs SET status = 'succeeded', finished_at = clock_timestamp(),
			lease_token = NULL, lease_until = NULL
			WHERE id = $1 AND lease_token = $2 AND status = 'running'`, c.ID, c.LeaseToken)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrLeaseLost
		}

		// Planner (a pure function in the real engine; inlined here).
		rows, err := tx.Query(ctx, "SELECT node_id, status FROM node_runs WHERE execution_id = $1 AND scope = ''", c.ExecutionID)
		if err != nil {
			return err
		}
		status := map[string]string{}
		for rows.Next() {
			var n, s string
			if err := rows.Scan(&n, &s); err != nil {
				return err
			}
			status[n] = s
		}
		if err := rows.Err(); err != nil {
			return err
		}
		enqueued := 0
		for _, succ := range q.Graph.Succ[c.NodeID] {
			if _, exists := status[succ]; exists {
				continue
			}
			ready := true
			for _, p := range q.Graph.Pred[succ] {
				if status[p] != "succeeded" {
					ready = false
					break
				}
			}
			if !ready {
				continue
			}
			if _, err := tx.Exec(ctx,
				"INSERT INTO node_runs (id, tenant_id, execution_id, node_id, status) VALUES ($1, $2, $3, $4, 'queued')",
				uuid.Must(uuid.NewV7()), c.TenantID, c.ExecutionID, succ); err != nil {
				return err
			}
			enqueued++
		}
		if enqueued == 0 && !anyActive(status) {
			if _, err := tx.Exec(ctx,
				"UPDATE executions SET status = 'succeeded', finished_at = clock_timestamp() WHERE id = $1", c.ExecutionID); err != nil {
				return err
			}
		}
		return nil
	})
}

func anyActive(status map[string]string) bool {
	for _, s := range status {
		if s == "queued" || s == "running" || s == "pending" {
			return true
		}
	}
	return false
}

// Worker claims node runs, executes Handle and commits via Complete.
type Worker struct {
	Q           *Queue
	ID          string
	Concurrency int
	Lease       time.Duration
	Poll        time.Duration
	UseNotify   bool
	Handle      func(ctx context.Context, c Claim) error
	OnError     func(error)
}

// Run blocks until ctx is cancelled and all in-flight runs have finished.
func (w *Worker) Run(ctx context.Context) error {
	wake := make(chan struct{}, 1)
	signal := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	if w.UseNotify {
		ready := make(chan error, 1)
		go w.listen(ctx, signal, ready)
		if err := <-ready; err != nil {
			return err
		}
	}
	done := make(chan struct{}, w.Concurrency)
	inflight := 0
	for {
		for drained := false; !drained; {
			select {
			case <-done:
				inflight--
			default:
				drained = true
			}
		}
		if ctx.Err() != nil {
			for ; inflight > 0; inflight-- {
				<-done
			}
			return nil
		}
		free := w.Concurrency - inflight
		claimed := 0
		if free > 0 {
			claims, err := w.Q.ClaimBatch(ctx, w.ID, free, w.Lease)
			if err != nil && ctx.Err() == nil {
				w.report(err)
			}
			claimed = len(claims)
			for _, c := range claims {
				inflight++
				go func(c Claim) {
					defer func() { done <- struct{}{}; signal() }()
					rctx := context.WithoutCancel(ctx)
					if err := w.Handle(rctx, c); err != nil {
						w.report(err)
						return
					}
					if err := w.Q.Complete(rctx, c); err != nil {
						w.report(err)
					}
				}(c)
			}
		}
		if free > 0 && claimed == free {
			continue // the queue probably holds more work
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-time.After(w.Poll):
		}
	}
}

func (w *Worker) listen(ctx context.Context, signal func(), ready chan<- error) {
	conn, err := w.Q.Pool.Acquire(ctx)
	if err != nil {
		ready <- err
		return
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "LISTEN cocon_jobs"); err != nil {
		ready <- err
		return
	}
	ready <- nil
	for {
		if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
			return
		}
		signal()
	}
}

func (w *Worker) report(err error) {
	if w.OnError != nil {
		w.OnError(err)
	}
}
