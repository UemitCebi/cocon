package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cocon.xebi.io/internal/engine/planner"
	"cocon.xebi.io/internal/store/sqlcgen"
)

// RunContext is everything a worker needs to execute a claimed run.
type RunContext struct {
	Run       sqlcgen.NodeRun
	Execution sqlcgen.Execution
	Inputs    []InputRef
	// PrevState is the state saved by the previous iteration of a Loop node.
	PrevState json.RawMessage
}

// LoadRunContext loads a claimed run with its execution, input references
// and, for Loop iterations after the first, the previous iteration's state.
func (s *Store) LoadRunContext(ctx context.Context, c Claim) (RunContext, error) {
	var rc RunContext
	err := s.InTenant(ctx, c.TenantID, func(q *sqlcgen.Queries) error {
		var err error
		if rc.Run, err = q.GetNodeRun(ctx, c.NodeRunID); err != nil {
			return fmt.Errorf("store: load node run: %w", err)
		}
		if rc.Execution, err = q.GetExecution(ctx, c.ExecutionID); err != nil {
			return fmt.Errorf("store: load execution: %w", err)
		}
		if err := json.Unmarshal(rc.Run.Inputs, &rc.Inputs); err != nil {
			return fmt.Errorf("store: decode inputs: %w", err)
		}
		if rc.Run.Iteration > 1 {
			parent := rc.Run.Scope[:max(0, strings.LastIndexByte(rc.Run.Scope, '/'))]
			prevScope := planner.IterScope(parent, c.NodeID, int(rc.Run.Iteration)-1)
			prev, err := q.GetNodeRunByKey(ctx, sqlcgen.GetNodeRunByKeyParams{ExecutionID: c.ExecutionID, NodeID: c.NodeID, Scope: prevScope})
			if err != nil {
				return fmt.Errorf("store: load previous loop run: %w", err)
			}
			rc.PrevState = prev.State
		}
		return nil
	})
	return rc, err
}

// RunInputs returns the input references of a node run (nil if the run does
// not exist); nodes["<id>"] follows them back through lineage (ADR 0045).
func (s *Store) RunInputs(ctx context.Context, tenantID, executionID uuid.UUID, nodeID, scope string) ([]InputRef, error) {
	var refs []InputRef
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		r, err := q.GetNodeRunByKey(ctx, sqlcgen.GetNodeRunByKeyParams{ExecutionID: executionID, NodeID: nodeID, Scope: scope})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: load run %s@%q: %w", nodeID, scope, err)
		}
		if err := json.Unmarshal(r.Inputs, &refs); err != nil {
			return fmt.Errorf("store: decode inputs of %s@%q: %w", nodeID, scope, err)
		}
		return nil
	})
	return refs, err
}

// LoadOutputItems returns the items (JSON array) a run emitted on a port.
// A missing output (the run emitted nothing there) yields an empty array.
func (s *Store) LoadOutputItems(ctx context.Context, tenantID, executionID uuid.UUID, ref InputRef) (json.RawMessage, error) {
	var items json.RawMessage
	err := s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		o, err := q.GetNodeRunOutput(ctx, sqlcgen.GetNodeRunOutputParams{
			ExecutionID: executionID, NodeID: ref.FromNode, Scope: ref.FromScope, Port: ref.FromPort,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			items = json.RawMessage(`[]`)
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: load output %s@%q.%s: %w", ref.FromNode, ref.FromScope, ref.FromPort, err)
		}
		items, err = s.outputItems(ctx, tenantID, o.Items, o.ItemsBlob)
		return err
	})
	return items, err
}

// NotifyChannel is the channel on which Postgres announces queued node runs.
const NotifyChannel = "cocon_node_runs"

// ListenNodeRuns signals on the returned channel whenever node runs become
// queued. It reconnects after errors until ctx ends. Signals are coalesced.
func (s *Store) ListenNodeRuns(ctx context.Context, onError func(error)) <-chan struct{} {
	ch := make(chan struct{}, 1)
	signal := func(string) {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	go func() {
		for ctx.Err() == nil {
			err := s.listen(ctx, NotifyChannel, signal)
			if ctx.Err() != nil {
				return
			}
			onError(err)
			select {
			case <-time.After(time.Second):
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}

// listen calls fn with the payload of every notification on channel, and
// once with "" after connecting (to catch up on anything missed while not
// listening). It returns when the connection fails or ctx ends.
func (s *Store) listen(ctx context.Context, channel string, fn func(payload string)) error {
	// A dedicated connection, not one from the pool: LISTEN holds its
	// connection forever, and several listeners on a small pool would leave
	// no connections for claims and commits (deadlock, seen in CI).
	conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig.Copy())
	if err != nil {
		return fmt.Errorf("store: listen: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{channel}.Sanitize()); err != nil {
		return fmt.Errorf("store: listen: %w", err)
	}
	fn("")
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return fmt.Errorf("store: wait for notification: %w", err)
		}
		fn(n.Payload)
	}
}

// chanMap holds subscribers per execution id.
type chanMap struct {
	mu   sync.Mutex
	subs map[uuid.UUID]map[chan struct{}]bool
}

func (m *chanMap) add(id uuid.UUID) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	m.mu.Lock()
	if m.subs[id] == nil {
		m.subs[id] = map[chan struct{}]bool{}
	}
	m.subs[id][ch] = true
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		delete(m.subs[id], ch)
		if len(m.subs[id]) == 0 {
			delete(m.subs, id)
		}
		m.mu.Unlock()
	}
}

func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (m *chanMap) signal(id uuid.UUID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for ch := range m.subs[id] {
		notify(ch)
	}
}

func (m *chanMap) all() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, chs := range m.subs {
		for ch := range chs {
			notify(ch)
		}
	}
}
