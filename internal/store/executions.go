package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"cocon.xebi.io/internal/engine/planner"
	"cocon.xebi.io/internal/store/sqlcgen"
)

// Errors returned by the execution store.
var (
	ErrLeaseLost         = errors.New("store: lease lost (run was reclaimed or completed by another worker)")
	ErrOutputTooLarge    = errors.New("store: node output exceeds the per-port size limit")
	ErrExecutionFinished = errors.New("store: execution is not running")
)

// MaxPortBytes is the inline size limit per output port (ADR 0013).
const MaxPortBytes = 16 << 20

// ExecutionRef identifies an execution and the version it runs.
type ExecutionRef struct {
	ID         uuid.UUID
	TenantID   uuid.UUID
	WorkflowID uuid.UUID
	VersionID  string
}

// PlanFunc runs the planner for an execution. It is called inside the
// execution's commit transaction with the execution row locked.
type PlanFunc func(ctx context.Context, exec ExecutionRef, st planner.State) ([]planner.Action, error)

// Output is the result of one output port: a JSON array of items.
type Output struct {
	Port  string
	Items json.RawMessage
	Count int
	// Schema is the inferred JSON Schema of the items (optional, ENGINE.md §6.5).
	Schema json.RawMessage
	// Blob is set when the items were offloaded to the blob store; they are
	// then not stored inline.
	Blob string
}

// StartParams describe a new execution started by a trigger.
type StartParams struct {
	ExecutionID   uuid.UUID
	TenantID      uuid.UUID
	WorkflowID    uuid.UUID
	VersionID     string
	Mode          string // manual | retry | webhook | schedule | subworkflow | error | test | approval | agent
	Vars          json.RawMessage
	TriggerNodeID string
	TriggerOutput Output // what the trigger emits (e.g. the API input payload)
	Traceparent   string // W3C trace context of the starting span ("" without tracing)
	// DedupKey deduplicates webhook deliveries per trigger node: a key seen
	// before returns *DuplicateError and starts nothing.
	DedupKey string
	// Depth is the sub-workflow nesting depth (0 for top-level executions).
	Depth int
	// Parent is set for a child execution whose parent run waits for it.
	Parent *Parent
	// BlobIDs are the blobs the trigger items reference (checked by the caller).
	BlobIDs []string
	// State is the workflow state snapshot of a test execution (ADR 0032);
	// other modes read the workflow's saved state.
	State json.RawMessage
	// Trace links an agent action to its trace (ADR 0045).
	Trace *TraceCall
}

// Parent links a child execution to the Execute Sub-Workflow run that
// waits for it (ADR 0024).
type Parent struct {
	ExecutionID uuid.UUID
	RunID       uuid.UUID
	Index       int // position among the run's children
}

// StartExecution creates the execution with its succeeded trigger run and
// plans the first node runs, all in one transaction.
func (s *Store) StartExecution(ctx context.Context, p StartParams, plan PlanFunc) error {
	if err := checkOutputs([]Output{p.TriggerOutput}); err != nil {
		return err // before opening a transaction
	}
	if err := s.offloadStart(ctx, &p); err != nil {
		return err
	}
	return s.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) error {
		return startExecution(ctx, q, p, plan)
	})
}

// startExecution is StartExecution inside a caller's tenant transaction.
func startExecution(ctx context.Context, q *sqlcgen.Queries, p StartParams, plan PlanFunc) error {
	if len(p.Vars) == 0 {
		p.Vars = json.RawMessage(`{}`)
	}
	if err := checkOutputs([]Output{p.TriggerOutput}); err != nil {
		return err
	}
	if p.DedupKey != "" {
		n, err := q.InsertDelivery(ctx, sqlcgen.InsertDeliveryParams{TenantID: p.TenantID, WorkflowID: p.WorkflowID,
			NodeID: p.TriggerNodeID, Key: p.DedupKey, ExecutionID: p.ExecutionID})
		if err != nil {
			return fmt.Errorf("store: insert delivery: %w", err)
		}
		if n == 0 {
			first, err := q.GetDelivery(ctx, sqlcgen.GetDeliveryParams{WorkflowID: p.WorkflowID, NodeID: p.TriggerNodeID, Key: p.DedupKey})
			if err != nil {
				return fmt.Errorf("store: load delivery: %w", err)
			}
			return &DuplicateError{ExecutionID: first}
		}
	}
	state, stateVersion := p.State, int64(0)
	if p.Mode != "test" {
		var err error
		if state, stateVersion, err = readState(ctx, q, p.WorkflowID); err != nil {
			return err
		}
	}
	if len(state) == 0 {
		state = json.RawMessage(`{}`)
	}
	ins := sqlcgen.InsertExecutionParams{
		ID: p.ExecutionID, TenantID: p.TenantID, WorkflowID: p.WorkflowID,
		VersionID: p.VersionID, Mode: p.Mode, Vars: p.Vars, Traceparent: optText(p.Traceparent), ResumeToken: optText(ResumeToken()),
		Depth: int32(p.Depth), //nolint:gosec // capped by the engine
		State: state, StateVersion: stateVersion,
	}
	if p.Trace != nil {
		if err := recordTraceCall(ctx, q, p.TenantID, p.Trace); err != nil {
			return err
		}
		ins.TraceID = pgUUID(p.Trace.ID)
	}
	if p.Parent != nil {
		ins.ParentExecutionID, ins.ParentRunID = pgUUID(p.Parent.ExecutionID), pgUUID(p.Parent.RunID)
		ins.ChildIndex = pgtype.Int4{Int32: int32(p.Parent.Index), Valid: true} //nolint:gosec // at most MaxChildren
	}
	if err := q.InsertExecution(ctx, ins); err != nil {
		return fmt.Errorf("store: insert execution: %w", err)
	}
	runID := uuid.Must(uuid.NewV7())
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	if err := q.InsertNodeRun(ctx, sqlcgen.InsertNodeRunParams{
		ID: runID, TenantID: p.TenantID, ExecutionID: p.ExecutionID, NodeID: p.TriggerNodeID,
		Status: string(planner.StatusSucceeded), Idempotent: true, Inputs: []byte(`[]`),
		StartedAt: now, FinishedAt: now,
	}); err != nil {
		return fmt.Errorf("store: insert trigger run: %w", err)
	}
	if err := insertOutputs(ctx, q, p.TenantID, runID, []Output{p.TriggerOutput}); err != nil {
		return err
	}
	if err := insertBlobRefs(ctx, q, p.TenantID, p.ExecutionID, p.BlobIDs); err != nil {
		return err
	}
	return replan(ctx, q, p.ExecutionID, plan)
}

// Claim is a node run leased to a worker.
type Claim struct {
	NodeRunID   uuid.UUID
	TenantID    uuid.UUID
	ExecutionID uuid.UUID
	NodeID      string
	LeaseToken  uuid.UUID
}

// ClaimNodeRuns leases up to limit queued node runs, honouring per-tenant
// caps (tenants.max_running_node_runs, else tenantCap). A zero tenant claims
// across all tenants; otherwise only that tenant's runs are claimed.
func (s *Store) ClaimNodeRuns(ctx context.Context, worker string, limit int, lease time.Duration, tenantCap int, tenant uuid.UUID) ([]Claim, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, tenant_id, execution_id, node_id, lease_token FROM claim_node_runs($1, $2, make_interval(secs => $3), $4, $5)`,
		worker, limit, lease.Seconds(), tenantCap, pgtype.UUID{Bytes: tenant, Valid: tenant != uuid.Nil})
	if err != nil {
		return nil, fmt.Errorf("store: claim: %w", err)
	}
	claims, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Claim, error) {
		var c Claim
		err := r.Scan(&c.NodeRunID, &c.TenantID, &c.ExecutionID, &c.NodeID, &c.LeaseToken)
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: claim: %w", err)
	}
	return claims, nil
}

// Heartbeat extends the lease and reports whether cancellation was requested.
func (s *Store) Heartbeat(ctx context.Context, c Claim, lease time.Duration) (cancelRequested bool, err error) {
	err = s.InTenant(ctx, c.TenantID, func(q *sqlcgen.Queries) error {
		cancelRequested, err = q.ExtendLease(ctx, sqlcgen.ExtendLeaseParams{
			ID: c.NodeRunID, LeaseToken: pgUUID(c.LeaseToken), LeaseSeconds: lease.Seconds(),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseLost
		}
		return err
	})
	return cancelRequested, err
}

// Result is the outcome of executing a claimed node run.
type Result struct {
	Failed    bool
	Cancelled bool            // stopped because the execution was cancelled
	Error     json.RawMessage // set when Failed
	Outputs   []Output
	LoopDone  bool            // Loop nodes: emitted on done
	State     json.RawMessage // node-private durable state (Loop cursor)
	// StateWrites are workflow state changes saved when the execution
	// succeeds (ADR 0032).
	StateWrites json.RawMessage
	Metrics     *RunMetrics // measurements of the attempt (optional)
	// Response answers the webhook request that started the execution
	// (Respond to Webhook); only the first response of an execution is kept.
	Response *Response
	// Wait suspends the run instead of completing it; Outputs are ignored.
	Wait *Wait
	// BlobIDs are the blobs the outputs reference (checked by the caller).
	BlobIDs []string
	// Children are sub-workflow executions started in the same transaction
	// (ADR 0024): a crash can neither lose nor duplicate them.
	Children []StartParams
}

// Wait is a suspension of a node run (ADR 0023).
type Wait struct {
	Until     time.Time // zero: until resumed
	Resumable bool      // a resume request may wake it
}

// RunMetrics are the measurements stored with a completed node run
// (node_runs.metrics, ENGINE.md §10).
type RunMetrics struct {
	ItemsIn     int   `json:"itemsIn"`
	ItemsOut    int   `json:"itemsOut"`
	OutputBytes int64 `json:"outputBytes"`
	DurationMs  int64 `json:"durationMs"`
	// Usage of metered services (LLM tokens, ADR 0035), also when the run failed.
	InputTokens  int64 `json:"inputTokens,omitempty"`
	OutputTokens int64 `json:"outputTokens,omitempty"`
}

// CompleteNodeRun stores the result and plans the next steps in one
// transaction. It returns ErrLeaseLost if the lease is no longer held.
func (s *Store) CompleteNodeRun(ctx context.Context, c Claim, r Result, plan PlanFunc) error {
	if err := checkOutputs(r.Outputs); err != nil {
		return err
	}
	if r.Failed || r.Cancelled {
		r.Children = nil
	}
	for i := range r.Children {
		if err := checkOutputs([]Output{r.Children[i].TriggerOutput}); err != nil {
			return err
		}
		if err := s.offloadStart(ctx, &r.Children[i]); err != nil {
			return err
		}
	}
	if !r.Failed && !r.Cancelled {
		ids, err := s.offload(ctx, c.TenantID, r.Outputs)
		if err != nil {
			return err
		}
		r.BlobIDs = append(r.BlobIDs, ids...)
	}
	if r.Wait != nil && !r.Cancelled && !r.Failed {
		return s.suspend(ctx, c, *r.Wait, r.Children, r.Metrics, plan)
	}
	status := planner.StatusSucceeded
	switch {
	case r.Cancelled:
		status = planner.StatusCancelled
	case r.Failed:
		status = planner.StatusFailed
	}
	return s.InTenant(ctx, c.TenantID, func(q *sqlcgen.Queries) error {
		if _, err := q.LockExecution(ctx, c.ExecutionID); err != nil {
			return fmt.Errorf("store: lock execution: %w", err)
		}
		n, err := q.CompleteNodeRun(ctx, sqlcgen.CompleteNodeRunParams{
			ID: c.NodeRunID, LeaseToken: pgUUID(c.LeaseToken), Status: string(status),
			LoopDone: r.LoopDone, State: nullJSON(r.State), Error: nullJSON(r.Error), Metrics: metricsJSON(r.Metrics),
			StateWrites: nullJSON(r.StateWrites),
		})
		if err != nil {
			return fmt.Errorf("store: complete node run: %w", err)
		}
		if n == 0 {
			return ErrLeaseLost
		}
		if err := insertOutputs(ctx, q, c.TenantID, c.NodeRunID, r.Outputs); err != nil {
			return err
		}
		if err := insertBlobRefs(ctx, q, c.TenantID, c.ExecutionID, r.BlobIDs); err != nil {
			return err
		}
		if err := startChildren(ctx, q, r.Children, plan); err != nil {
			return err
		}
		if r.Response != nil {
			headers, _ := json.Marshal(r.Response.Headers) // map[string]string: cannot fail
			if r.Response.Body == nil {
				r.Response.Body = []byte{}
			}
			if err := q.InsertExecutionResponse(ctx, sqlcgen.InsertExecutionResponseParams{ExecutionID: c.ExecutionID, TenantID: c.TenantID,
				Status: int32(r.Response.Status), Headers: headers, Body: r.Response.Body}); err != nil { //nolint:gosec // 100..599, checked by the node
				return fmt.Errorf("store: insert response: %w", err)
			}
		}
		return replan(ctx, q, c.ExecutionID, plan)
	})
}

// RetryNodeRun puts a failed attempt back into the queue at the given time.
func (s *Store) RetryNodeRun(ctx context.Context, c Claim, at time.Time, attemptErr json.RawMessage) error {
	return s.InTenant(ctx, c.TenantID, func(q *sqlcgen.Queries) error {
		n, err := q.RetryNodeRun(ctx, sqlcgen.RetryNodeRunParams{
			ID: c.NodeRunID, LeaseToken: pgUUID(c.LeaseToken), AvailableAt: at, AttemptError: attemptErr,
		})
		if err != nil {
			return fmt.Errorf("store: retry node run: %w", err)
		}
		if n == 0 {
			return ErrLeaseLost
		}
		return nil
	})
}

// SweptRun is a node run whose lease expired.
type SweptRun struct {
	NodeRunID   uuid.UUID
	TenantID    uuid.UUID
	ExecutionID uuid.UUID
	NewStatus   planner.Status // queued (requeued) or interrupted
}

// SweepExpired recovers runs with expired leases (ADR 0005) and re-plans
// executions whose runs were interrupted, so they can finish.
func (s *Store) SweepExpired(ctx context.Context, maxCrashAttempts int, plan PlanFunc) ([]SweptRun, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, tenant_id, execution_id, new_status FROM sweep_expired_node_runs($1)`, maxCrashAttempts)
	if err != nil {
		return nil, fmt.Errorf("store: sweep: %w", err)
	}
	swept, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (SweptRun, error) {
		var sr SweptRun
		var st string
		err := r.Scan(&sr.NodeRunID, &sr.TenantID, &sr.ExecutionID, &st)
		sr.NewStatus = planner.Status(st)
		return sr, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: sweep: %w", err)
	}
	var errs []error
	replanned := map[uuid.UUID]bool{}
	for _, sr := range swept {
		if sr.NewStatus != planner.StatusInterrupted || replanned[sr.ExecutionID] {
			continue
		}
		replanned[sr.ExecutionID] = true
		errs = append(errs, s.Replan(ctx, sr.TenantID, sr.ExecutionID, plan))
	}
	return swept, errors.Join(errs...)
}

// CancelExecution requests cancellation: queued runs are cancelled at once,
// running ones see the flag on their next heartbeat. The execution finishes
// as cancelled once nothing is running.
func (s *Store) CancelExecution(ctx context.Context, tenantID, executionID uuid.UUID, plan PlanFunc) error {
	return s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		if _, err := q.LockExecution(ctx, executionID); err != nil {
			return fmt.Errorf("store: lock execution: %w", err)
		}
		n, err := q.RequestCancel(ctx, executionID)
		if err != nil {
			return fmt.Errorf("store: cancel: %w", err)
		}
		if n == 0 {
			return ErrExecutionFinished
		}
		if err := q.CancelQueuedNodeRuns(ctx, executionID); err != nil {
			return fmt.Errorf("store: cancel queued runs: %w", err)
		}
		return replan(ctx, q, executionID, plan)
	})
}

// Replan runs the planner for an execution and applies its actions.
func (s *Store) Replan(ctx context.Context, tenantID, executionID uuid.UUID, plan PlanFunc) error {
	return s.InTenant(ctx, tenantID, func(q *sqlcgen.Queries) error {
		if _, err := q.LockExecution(ctx, executionID); err != nil {
			return fmt.Errorf("store: lock execution: %w", err)
		}
		return replan(ctx, q, executionID, plan)
	})
}

// replan must be called with the execution row locked.
func replan(ctx context.Context, q *sqlcgen.Queries, executionID uuid.UUID, plan PlanFunc) error {
	exec, err := q.LockExecution(ctx, executionID) // re-entrant within the transaction
	if err != nil {
		return fmt.Errorf("store: lock execution: %w", err)
	}
	if !Live(exec.Status) {
		return nil
	}
	rows, err := q.LoadRunStates(ctx, executionID)
	if err != nil {
		return fmt.Errorf("store: load run states: %w", err)
	}
	st := planner.State{Runs: make(map[planner.RunKey]planner.Run, len(rows)), Cancelled: exec.CancelRequestedAt.Valid}
	for _, r := range rows {
		run := planner.Run{Status: planner.Status(r.Status), LoopDone: r.LoopDone}
		if err := json.Unmarshal(r.ItemCounts, &run.Items); err != nil {
			return fmt.Errorf("store: decode item counts: %w", err)
		}
		st.Runs[planner.RunKey{NodeID: r.NodeID, Scope: r.Scope}] = run
	}

	ref := ExecutionRef{ID: exec.ID, TenantID: exec.TenantID, WorkflowID: exec.WorkflowID, VersionID: exec.VersionID}
	actions, err := plan(ctx, ref, st)
	if err != nil {
		return fmt.Errorf("store: plan: %w", err)
	}
	if err := applyActions(ctx, q, ref, actions); err != nil {
		return err
	}
	return setLiveStatus(ctx, q, exec.ID, st, actions)
}

// Live reports whether an execution status is not final (running or waiting).
func Live(status string) bool { return status == "running" || status == "waiting" }

// setLiveStatus makes the execution waiting when its only unfinished runs
// are waiting, and running otherwise (ADR 0023). A Finish action already set
// the final status.
func setLiveStatus(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, st planner.State, actions []planner.Action) error {
	busy, waiting := false, false
	for _, a := range actions {
		switch a.(type) {
		case planner.Finish:
			return nil
		case planner.Enqueue:
			busy = true
		}
	}
	for _, r := range st.Runs {
		switch r.Status {
		case planner.StatusQueued, planner.StatusRunning:
			busy = true
		case planner.StatusWaiting:
			waiting = true
		}
	}
	status := "running"
	if waiting && !busy {
		status = "waiting"
	}
	return q.SetExecutionLiveStatus(ctx, sqlcgen.SetExecutionLiveStatusParams{ID: id, Status: status})
}

// InputRef is the persisted form of planner.InputRef in node_runs.inputs.
type InputRef struct {
	Port      string `json:"port"`
	FromNode  string `json:"fromNode"`
	FromScope string `json:"fromScope"`
	FromPort  string `json:"fromPort"`
	Items     int    `json:"items"`
}

func applyActions(ctx context.Context, q *sqlcgen.Queries, exec ExecutionRef, actions []planner.Action) error {
	for _, a := range actions {
		switch a := a.(type) {
		case planner.Enqueue:
			if err := insertRun(ctx, q, exec, a.Key, a.Inputs, a.Iteration, a.Idempotent, planner.StatusQueued); err != nil {
				return err
			}
		case planner.Skip:
			if err := insertRun(ctx, q, exec, a.Key, a.Inputs, 0, true, planner.StatusSkipped); err != nil {
				return err
			}
		case planner.Finish:
			var errJSON []byte
			if a.Reason != "" {
				errJSON, _ = json.Marshal(map[string]string{"code": "stalled", "message": a.Reason})
			}
			if a.Status == planner.ExecutionSucceeded {
				stateErr, err := commitState(ctx, q, exec.ID)
				if err != nil {
					return err
				}
				if stateErr != nil {
					a.Status, errJSON = planner.ExecutionFailed, stateErr
				}
			}
			if err := q.FinishExecution(ctx, sqlcgen.FinishExecutionParams{ID: exec.ID, Status: string(a.Status), Error: errJSON}); err != nil {
				return fmt.Errorf("store: finish execution: %w", err)
			}
			if err := wakeParent(ctx, q, exec.ID); err != nil {
				return err
			}
			if a.Status == planner.ExecutionFailed {
				if err := q.QueueErrorTrigger(ctx, exec.ID); err != nil {
					return fmt.Errorf("store: queue error trigger: %w", err)
				}
				if err := flagRegression(ctx, q, exec); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("store: unknown planner action %T", a)
		}
	}
	return nil
}

func insertRun(ctx context.Context, q *sqlcgen.Queries, exec ExecutionRef, key planner.RunKey, inputs []planner.InputRef, iteration int, idempotent bool, status planner.Status) error {
	refs := make([]InputRef, len(inputs))
	for i, in := range inputs {
		refs[i] = InputRef{Port: in.Port, FromNode: in.From.NodeID, FromScope: in.From.Scope, FromPort: in.FromPort, Items: in.Items}
	}
	inputsJSON, err := json.Marshal(refs)
	if err != nil {
		return err
	}
	var finished pgtype.Timestamptz
	if status == planner.StatusSkipped {
		finished = pgtype.Timestamptz{Time: time.Now(), Valid: true}
	}
	err = q.InsertNodeRun(ctx, sqlcgen.InsertNodeRunParams{
		ID: uuid.Must(uuid.NewV7()), TenantID: exec.TenantID, ExecutionID: exec.ID,
		NodeID: key.NodeID, Scope: key.Scope, Iteration: int32(iteration), Status: string(status), //nolint:gosec // iteration is bounded by maxIterations
		Idempotent: idempotent, Inputs: inputsJSON, FinishedAt: finished,
	})
	if err != nil {
		return fmt.Errorf("store: insert node run %s@%q: %w", key.NodeID, key.Scope, err)
	}
	return nil
}

func insertOutputs(ctx context.Context, q *sqlcgen.Queries, tenantID, runID uuid.UUID, outputs []Output) error {
	for _, o := range outputs {
		items := o.Items
		if len(items) == 0 {
			items = json.RawMessage(`[]`)
		}
		size := len(items)
		if o.Blob != "" {
			items = nil
		}
		if err := q.InsertNodeRunOutput(ctx, sqlcgen.InsertNodeRunOutputParams{
			NodeRunID: runID, Port: o.Port, TenantID: tenantID,
			ItemCount: int32(o.Count), SizeBytes: int32(size), Items: items, //nolint:gosec // bounded by MaxPortBytes
			Schema: nullJSON(o.Schema), ItemsBlob: optText(o.Blob),
		}); err != nil {
			return fmt.Errorf("store: insert output %q: %w", o.Port, err)
		}
	}
	return nil
}

func checkOutputs(outputs []Output) error {
	for _, o := range outputs {
		if len(o.Items) > MaxPortBytes {
			return fmt.Errorf("%w: port %q has %d bytes (limit %d)", ErrOutputTooLarge, o.Port, len(o.Items), MaxPortBytes)
		}
		if o.Count < 0 {
			return fmt.Errorf("store: negative item count on port %q", o.Port)
		}
	}
	return nil
}

func pgUUID(u uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: u, Valid: true} }

func nullJSON(b json.RawMessage) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}

// ErrExecutionRunning reports an operation that needs a finished execution.
var ErrExecutionRunning = errors.New("store: execution is still running")

// RetryParams creates a retry of a finished execution.
type RetryParams struct {
	TenantID   uuid.UUID
	OriginalID uuid.UUID
	RetryID    uuid.UUID
	// KeepNodes are the nodes whose succeeded and skipped runs are carried
	// over (all nodes that are not downstream of the retried node).
	KeepNodes []string
	// Traceparent of the span that started the retry ("" without tracing).
	Traceparent string
}

// RetryExecution creates execution RetryID (mode retry, same version and
// vars, retry_of OriginalID), carries over the kept runs by reference and
// plans the rest, in one transaction.
func (s *Store) RetryExecution(ctx context.Context, p RetryParams, plan PlanFunc) error {
	return s.InTenant(ctx, p.TenantID, func(q *sqlcgen.Queries) error {
		orig, err := q.LockExecution(ctx, p.OriginalID)
		if err != nil {
			return notFound(err)
		}
		if Live(orig.Status) {
			return ErrExecutionRunning
		}
		ex, err := q.GetExecution(ctx, p.OriginalID)
		if err != nil {
			return err
		}
		if ex.DataPrunedAt.Valid {
			return ErrDataPruned
		}
		state, stateVersion, err := readState(ctx, q, ex.WorkflowID)
		if err != nil {
			return err
		}
		if err := q.InsertRetryExecution(ctx, sqlcgen.InsertRetryExecutionParams{ID: p.RetryID, TenantID: p.TenantID,
			WorkflowID: ex.WorkflowID, VersionID: ex.VersionID, Vars: ex.Vars, RetryOf: pgUUID(p.OriginalID), Traceparent: optText(p.Traceparent),
			ResumeToken: optText(ResumeToken()), State: state, StateVersion: stateVersion}); err != nil {
			return fmt.Errorf("store: insert retry execution: %w", err)
		}
		if _, err := q.CopyNodeRuns(ctx, sqlcgen.CopyNodeRunsParams{RetryID: p.RetryID, OriginalID: p.OriginalID, NodeIds: p.KeepNodes}); err != nil {
			return fmt.Errorf("store: copy node runs: %w", err)
		}
		return replan(ctx, q, p.RetryID, plan)
	})
}

func metricsJSON(m *RunMetrics) []byte {
	if m == nil {
		return nil
	}
	b, _ := json.Marshal(m) // plain struct: cannot fail
	return b
}

// QueueStat is the queue of one tenant (queue_stats()).
type QueueStat struct {
	TenantID           uuid.UUID
	Ready              int64 // queued and due
	Delayed            int64 // queued with a future available_at (retry backoff)
	Running            int64
	OldestReadySeconds float64 // age of the oldest due run
}

// QueueStats returns the queue per tenant with queued or running runs.
// It reads across tenants (queue_stats() bypasses RLS) and returns counts only.
func (s *Store) QueueStats(ctx context.Context) ([]QueueStat, error) {
	rows, err := s.pool.Query(ctx, "SELECT tenant_id, ready, delayed, running, oldest_ready_seconds FROM queue_stats()")
	if err != nil {
		return nil, fmt.Errorf("store: queue stats: %w", err)
	}
	stats, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (QueueStat, error) {
		var q QueueStat
		err := r.Scan(&q.TenantID, &q.Ready, &q.Delayed, &q.Running, &q.OldestReadySeconds)
		return q, err
	})
	if err != nil {
		return nil, fmt.Errorf("store: queue stats: %w", err)
	}
	return stats, nil
}

func optText(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }

// suspend puts a running node run into status waiting and replans, which
// marks the execution waiting when nothing else runs.
func (s *Store) suspend(ctx context.Context, c Claim, w Wait, children []StartParams, m *RunMetrics, plan PlanFunc) error {
	until := pgtype.Timestamptz{Time: w.Until, Valid: !w.Until.IsZero()} // NULL: no time (9999-12-31)
	return s.InTenant(ctx, c.TenantID, func(q *sqlcgen.Queries) error {
		exec, err := q.LockExecution(ctx, c.ExecutionID)
		if err != nil {
			return fmt.Errorf("store: lock execution: %w", err)
		}
		n, err := q.SuspendNodeRun(ctx, sqlcgen.SuspendNodeRunParams{ID: c.NodeRunID, LeaseToken: pgUUID(c.LeaseToken),
			Until: until, Resumable: w.Resumable, Metrics: metricsJSON(m)})
		if err != nil {
			return fmt.Errorf("store: suspend node run: %w", err)
		}
		if n == 0 {
			return ErrLeaseLost
		}
		if exec.CancelRequestedAt.Valid {
			// Cancelled while the node ran: CancelExecution only cancelled
			// queued and waiting runs, so cancel this one now instead of
			// letting it wait, and start no children.
			if err := q.CancelQueuedNodeRuns(ctx, c.ExecutionID); err != nil {
				return fmt.Errorf("store: cancel waiting run: %w", err)
			}
			return replan(ctx, q, c.ExecutionID, plan)
		}
		if err := startChildren(ctx, q, children, plan); err != nil {
			return err
		}
		return replan(ctx, q, c.ExecutionID, plan)
	})
}

// startChildren starts sub-workflow executions inside the parent run's
// transaction. The children are new rows, so no second execution lock is
// waited for.
func startChildren(ctx context.Context, q *sqlcgen.Queries, children []StartParams, plan PlanFunc) error {
	for _, p := range children {
		if err := startExecution(ctx, q, p, plan); err != nil {
			return fmt.Errorf("store: start child execution: %w", err)
		}
	}
	if len(children) == 0 || children[0].Parent == nil {
		return nil
	}
	// A child that finished while starting woke the parent before its later
	// siblings existed: decide again now that all of them do.
	run := children[0].Parent.RunID
	if err := q.UnwakeRun(ctx, run); err != nil {
		return fmt.Errorf("store: reset parent run: %w", err)
	}
	if _, err := q.WakeParentRun(ctx, run); err != nil {
		return fmt.Errorf("store: wake parent run: %w", err)
	}
	return nil
}

// offloadStart offloads a large trigger output of a new execution.
func (s *Store) offloadStart(ctx context.Context, p *StartParams) error {
	outs := []Output{p.TriggerOutput}
	ids, err := s.offload(ctx, p.TenantID, outs)
	if err != nil {
		return err
	}
	p.TriggerOutput = outs[0]
	p.BlobIDs = append(p.BlobIDs, ids...)
	return nil
}
