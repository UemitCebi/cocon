package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/expression"
	"cocon.xebi.io/internal/schema"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/tracing"
	"cocon.xebi.io/internal/wfstate"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
)

// WorkerConfig tunes a worker. Zero values get defaults.
type WorkerConfig struct {
	ID           string        // unique per process
	Concurrency  int           // parallel node runs (default 16)
	Lease        time.Duration // lease per claim, renewed by heartbeats (default 30s)
	PollInterval time.Duration // fallback when notifications are missed (default 2s)
	TenantCap    int           // default per-tenant cap on running node runs (default 32)
	NodeTimeout  time.Duration // default node timeout (default 5m, ADR 0013)
	// TenantID restricts the worker to one tenant's runs (cocon run); zero
	// means all tenants.
	TenantID uuid.UUID
}

func (c *WorkerConfig) defaults() {
	if c.Concurrency <= 0 {
		c.Concurrency = 16
	}
	if c.Lease <= 0 {
		c.Lease = 30 * time.Second
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 2 * time.Second
	}
	if c.TenantCap <= 0 {
		c.TenantCap = 32
	}
	if c.NodeTimeout <= 0 {
		c.NodeTimeout = 5 * time.Minute
	}
	if c.ID == "" {
		c.ID = "worker"
	}
}

// Worker claims node runs and executes them.
type Worker struct {
	engine *Engine
	cfg    WorkerConfig
	log    *slog.Logger
}

// NewWorker creates a worker.
func NewWorker(e *Engine, cfg WorkerConfig, log *slog.Logger) *Worker {
	cfg.defaults()
	return &Worker{engine: e, cfg: cfg, log: log.With("worker", cfg.ID)}
}

// Run claims and executes node runs until ctx ends, then waits for in-flight
// runs (their leases expire if the process is killed instead).
func (w *Worker) Run(ctx context.Context) error {
	notify := w.engine.store.ListenNodeRuns(ctx, func(err error) { w.log.Warn("listen failed, retrying", "err", err) })
	slots := make(chan struct{}, w.cfg.Concurrency)
	var wg sync.WaitGroup
	defer wg.Wait()

	// Runs execute with a context that is not cancelled on shutdown: in-flight
	// work finishes and commits (graceful drain).
	runCtx := context.WithoutCancel(ctx)
	ticker := time.NewTicker(w.cfg.PollInterval)
	defer ticker.Stop()
	freed := make(chan struct{}, 1)

	for {
		free := w.cfg.Concurrency - len(slots)
		if free > 0 {
			start := time.Now()
			claims, err := w.engine.store.ClaimNodeRuns(ctx, w.cfg.ID, free, w.cfg.Lease, w.cfg.TenantCap, w.cfg.TenantID)
			if err != nil && ctx.Err() == nil {
				w.log.Error("claim failed", "err", err)
			}
			if ctx.Err() == nil {
				w.engine.obs.Claimed(len(claims), time.Since(start), err)
			}
			for _, c := range claims {
				slots <- struct{}{}
				wg.Add(1)
				go func() {
					defer func() {
						<-slots
						wg.Done()
						select {
						case freed <- struct{}{}:
						default:
						}
					}()
					w.process(runCtx, c)
				}()
			}
			if len(claims) == free {
				continue // there may be more work
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-notify:
		case <-ticker.C:
		case <-freed:
		}
	}
}

// runStats collects what an attempt reports to the observer.
type runStats struct {
	nodeType string
	outcome  string
	duration time.Duration // time spent in the node's Execute
	metrics  *store.RunMetrics
}

// process executes one claimed run and commits its result.
func (w *Worker) process(ctx context.Context, c store.Claim) {
	log := w.log.With("tenant_id", c.TenantID, "execution_id", c.ExecutionID, "node_id", c.NodeID, "node_run_id", c.NodeRunID)
	st := &runStats{nodeType: "unknown"}
	err := w.execute(ctx, c, log, st)
	switch {
	case errors.Is(err, store.ErrLeaseLost):
		st.outcome = OutcomeLeaseLost
		log.Warn("lease lost; result discarded")
	case err != nil:
		st.outcome = OutcomeError
		log.Error("node run processing failed; lease will expire and the sweeper recovers it", "err", err)
	}
	if st.outcome != "" {
		w.engine.obs.NodeRun(st.nodeType, st.outcome, st.duration)
	}
}

func (w *Worker) execute(ctx context.Context, c store.Claim, log *slog.Logger, st *runStats) (err error) {
	rc, err := w.engine.store.LoadRunContext(ctx, c)
	if err != nil {
		return err
	}
	// The node span joins the execution's trace (executions.traceparent).
	ctx, span := tracer.Start(tracing.WithTraceparent(ctx, rc.Execution.Traceparent.String), "node",
		trace.WithAttributes(attrTenantID.String(c.TenantID.String()), attrWorkflowID.String(rc.Execution.WorkflowID.String()),
			attrExecutionID.String(c.ExecutionID.String()), attrNodeID.String(c.NodeID), attrNodeRunID.String(c.NodeRunID.String()),
			attrScope.String(rc.Run.Scope), attrAttempt.Int64(int64(rc.Run.Attempt))))
	defer func() { endNodeSpan(span, st, err) }()
	if sc := span.SpanContext(); sc.IsValid() {
		log = log.With("trace_id", sc.TraceID().String())
	}
	g, err := w.engine.Graph(ctx, c.TenantID, rc.Execution.WorkflowID, rc.Execution.VersionID)
	if err != nil {
		return err
	}
	node, ok := g.Node(c.NodeID)
	if !ok {
		return fmt.Errorf("runner: node %q not in graph", c.NodeID)
	}
	st.nodeType = node.Type.String()
	impl, ok := w.engine.registry.Node(node.Type)
	if !ok {
		return fmt.Errorf("runner: node type %s not installed", node.Type)
	}

	in, err := w.buildInput(ctx, c, rc, node, impl, log)
	if err != nil {
		return err
	}
	out := &output{ports: map[string][]sdk.Item{}, inputs: map[string]int{}}
	for port, items := range in.ports {
		out.inputs[port] = len(items)
	}

	// Execute with timeout; heartbeats renew the lease and deliver cancellation.
	timeout := w.cfg.NodeTimeout
	if d, err := time.ParseDuration(node.Def.Settings.Timeout); err == nil && d > 0 {
		timeout = d
	}
	runCtx, cancelRun := context.WithTimeoutCause(ctx, timeout, fmt.Errorf("node timed out after %s", timeout))
	defer cancelRun()
	in.ctx = runCtx
	cancelled, leaseLost := w.heartbeat(runCtx, cancelRun, c)
	start := time.Now()
	execErr := safeExecute(runCtx, impl, in, out)
	if execErr == nil {
		execErr = out.err
	}
	cancelRun()
	st.duration = time.Since(start)
	log.Debug("node executed", "duration", st.duration, "err", execErr)
	out.mu.Lock()
	m := &store.RunMetrics{DurationMs: st.duration.Milliseconds(), InputTokens: out.usage.InputTokens, OutputTokens: out.usage.OutputTokens}
	out.mu.Unlock()
	st.metrics = m
	for _, items := range in.ports {
		m.ItemsIn += len(items)
	}
	fail := func(err error) error { return w.handleError(ctx, c, node, int(rc.Run.Attempt), err, &in.redact, m, st) }

	switch {
	case leaseLost():
		return store.ErrLeaseLost
	case cancelled():
		st.outcome = OutcomeCancelled
		return w.engine.store.CompleteNodeRun(ctx, c, store.Result{Cancelled: true, Error: errorJSON(errors.New("execution cancelled")), Metrics: m}, w.engine.Plan)
	case execErr != nil:
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			// The node exceeded its timeout: report the cause, allow retries.
			execErr = sdk.WithCode(sdk.Retryable(context.Cause(runCtx)), "timeout")
		}
		return fail(execErr)
	}

	var children []store.StartParams
	if out.children != nil {
		if children, err = w.engine.childParams(ctx, c, rc, out.children); err != nil {
			return fail(err)
		}
	}
	if wt := out.wait; wt != nil {
		if wt.Until.IsZero() && !wt.Resumable && (out.children == nil || !out.children.wait) {
			return fail(sdk.Permanent(errors.New("node suspended without a wake time and not resumable")))
		}
		st.outcome = OutcomeWaiting
		return w.engine.store.CompleteNodeRun(ctx, c, store.Result{Wait: &store.Wait{Until: wt.Until, Resumable: wt.Resumable},
			Children: children, Metrics: m}, w.engine.Plan)
	}
	res := store.Result{LoopDone: out.loopDone, State: out.state, Metrics: m, Children: children}
	if out.wfWrites != nil {
		b, err := json.Marshal(out.wfWrites)
		if err != nil {
			return fail(sdk.Permanent(fmt.Errorf("encode state changes: %w", err)))
		}
		res.StateWrites = in.redact.bytes(b)
	}
	for _, port := range slices.Sorted(maps.Keys(out.ports)) {
		res.BlobIDs = append(res.BlobIDs, blobIDs(out.ports[port])...)
	}
	if err := w.engine.store.CheckBlobs(ctx, c.TenantID, res.BlobIDs); err != nil {
		if errors.Is(err, store.ErrUnknownBlob) {
			return fail(sdk.Permanent(err))
		}
		return err
	}
	if r := out.response; r != nil && rc.Execution.Mode == "webhook" {
		res.Response = &store.Response{Status: r.Status, Headers: r.Headers, Body: in.redact.bytes(r.Body)}
	}
	for _, port := range slices.Sorted(maps.Keys(out.ports)) {
		b, err := json.Marshal(out.ports[port])
		if err != nil {
			return fail(sdk.Permanent(fmt.Errorf("encode output: %w", err)))
		}
		b = in.redact.bytes(b)
		res.Outputs = append(res.Outputs, store.Output{Port: port, Items: b, Count: len(out.ports[port]), Schema: inferSchema(b)})
		m.ItemsOut += len(out.ports[port])
		m.OutputBytes += int64(len(b))
	}
	st.outcome = OutcomeSucceeded
	err = w.engine.store.CompleteNodeRun(ctx, c, res, w.engine.Plan)
	if errors.Is(err, store.ErrOutputTooLarge) {
		m.ItemsOut, m.OutputBytes = 0, 0
		return fail(sdk.Permanent(err))
	}
	return err
}

// handleError applies retry policy, then the node's onError setting for
// errors that concern the whole run (per-item errors are handled by sdk.PerItem).
func (w *Worker) handleError(ctx context.Context, c store.Claim, node *graph.Node, attempt int, execErr error, red *redactor, m *store.RunMetrics, st *runStats) error {
	if r := node.Def.Settings.Retry; r != nil && sdk.IsRetryable(execErr) && attempt < r.MaxAttempts {
		st.outcome = OutcomeRetrying
		return w.engine.store.RetryNodeRun(ctx, c, time.Now().Add(backoff(r, attempt)), red.bytes(errorJSON(execErr)))
	}
	item := sdk.RunErrorItem(execErr)
	switch node.Def.Settings.OnError {
	case "continue", "errorOutput":
		port := workflow.PortMain
		if node.Def.Settings.OnError == "errorOutput" {
			port = workflow.PortError
		}
		b, _ := json.Marshal([]sdk.Item{item})
		b = red.bytes(b)
		m.ItemsOut, m.OutputBytes = 1, int64(len(b))
		st.outcome = OutcomeErrorOutput
		return w.engine.store.CompleteNodeRun(ctx, c, store.Result{Outputs: []store.Output{{Port: port, Items: b, Count: 1, Schema: inferSchema(b)}}, Metrics: m}, w.engine.Plan)
	default:
		st.outcome = OutcomeFailed
		return w.engine.store.CompleteNodeRun(ctx, c, store.Result{Failed: true, Error: red.bytes(errorJSON(execErr)), Metrics: m}, w.engine.Plan)
	}
}

// backoff returns the delay before attempt+1 (exponential with ±20% jitter by default).
func backoff(r *workflow.Retry, attempt int) time.Duration {
	initial, maxDelay := time.Second, time.Minute
	if d, err := time.ParseDuration(r.InitialDelay); err == nil {
		initial = d
	}
	if d, err := time.ParseDuration(r.MaxDelay); err == nil {
		maxDelay = d
	}
	d := initial
	if r.Backoff != "fixed" {
		d = time.Duration(float64(initial) * math.Pow(2, float64(attempt-1)))
		d = time.Duration(float64(d) * (0.8 + 0.4*rand.Float64())) //nolint:gosec // jitter, not security
	}
	return min(d, maxDelay)
}

// heartbeat renews the lease every Lease/3 until ctx ends. It cancels the run
// when the execution is cancelled or the lease is lost.
func (w *Worker) heartbeat(ctx context.Context, cancelRun context.CancelFunc, c store.Claim) (cancelled, leaseLost func() bool) {
	var mu sync.Mutex
	var isCancelled, isLost bool
	go func() {
		t := time.NewTicker(w.cfg.Lease / 3)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			cancel, err := w.engine.store.Heartbeat(ctx, c, w.cfg.Lease)
			mu.Lock()
			switch {
			case errors.Is(err, store.ErrLeaseLost):
				isLost = true
			case err == nil && cancel:
				isCancelled = true
			}
			stop := isLost || isCancelled
			mu.Unlock()
			if stop {
				cancelRun()
				return
			}
		}
	}()
	get := func(p *bool) func() bool {
		return func() bool { mu.Lock(); defer mu.Unlock(); return *p }
	}
	return get(&isCancelled), get(&isLost)
}

// safeExecute turns panics in node code into permanent errors.
func safeExecute(ctx context.Context, n sdk.Node, in sdk.Input, out sdk.Output) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = sdk.Permanent(fmt.Errorf("node panicked: %v\n%s", r, debug.Stack()))
		}
	}()
	return n.Execute(ctx, in, out)
}

func (w *Worker) buildInput(ctx context.Context, c store.Claim, rc store.RunContext, node *graph.Node, impl sdk.Node, log *slog.Logger) (*input, error) {
	var vars map[string]any
	if len(rc.Execution.Vars) > 0 {
		if err := sdk.DecodeJSON(rc.Execution.Vars, &vars); err != nil {
			return nil, fmt.Errorf("runner: decode vars: %w", err)
		}
	}
	nvars, _ := expression.Normalize(vars).(map[string]any)
	var wstate map[string]any
	if len(rc.Execution.State) > 0 {
		if err := sdk.DecodeJSON(rc.Execution.State, &wstate); err != nil {
			return nil, fmt.Errorf("runner: decode workflow state: %w", err)
		}
	}
	nstate, _ := expression.Normalize(wstate).(map[string]any)
	resumeURL := w.engine.resumeURL(c.ExecutionID, rc.Execution.ResumeToken.String)
	var resume *sdk.Resume
	if len(rc.Run.Resume) > 0 {
		resume = &sdk.Resume{}
		if err := json.Unmarshal(rc.Run.Resume, resume); err != nil {
			return nil, fmt.Errorf("runner: decode resume: %w", err)
		}
	}
	in := &input{store: w.engine.store, runID: c.NodeRunID, resume: resume, ports: map[string][]sdk.Item{}, params: node.Params, state: rc.PrevState, log: log,
		itemPort: firstInput(impl), paramSchema: w.engine.registry.ParamSchema(node.Type),
		tenantID: c.TenantID, workflowID: rc.Execution.WorkflowID, creds: node.Def.Credentials,
		slots: impl.Describe().Credentials, vault: w.engine.vault,
		vars: nvars, wfState: wstate, wfStateNorm: nstate,
		execution: map[string]any{
			"id": c.ExecutionID.String(), "mode": rc.Execution.Mode, "startedAt": rc.Execution.CreatedAt,
			"workflowId": rc.Execution.WorkflowID.String(), "versionId": rc.Execution.VersionID, "resumeUrl": resumeURL,
		},
		info: sdk.ExecutionInfo{
			ExecutionID: c.ExecutionID.String(), WorkflowID: rc.Execution.WorkflowID.String(), Mode: rc.Execution.Mode,
			Vars: nvars, NodeID: node.ID, NodeName: node.Name, Scope: rc.Run.Scope,
			Iteration: int(rc.Run.Iteration), Attempt: int(rc.Run.Attempt), OnError: node.Def.Settings.OnError,
			ResumeURL: resumeURL,
		}}
	if len(node.Refs) > 0 {
		byID := make(map[string]*graph.Node, len(node.Refs))
		for _, t := range node.Refs {
			byID[t.ID] = t
		}
		in.refs = map[string][]*graph.Node{}
		for name, v := range node.Params {
			for _, id := range expression.NodeRefs(v) {
				in.refs[name] = append(in.refs[name], byID[id])
			}
		}
		in.pairing = &pairing{store: w.engine.store, tenant: c.TenantID, exec: c.ExecutionID, scope: rc.Run.Scope,
			inputs: rc.Inputs, port: in.itemPort, outputs: map[outKey][]sdk.Item{},
			runInputs: map[runKey][]store.InputRef{}, runInputLoaded: map[runKey]bool{}}
	}
	for _, ref := range rc.Inputs {
		if ref.Items == 0 {
			continue
		}
		raw, err := w.engine.store.LoadOutputItems(ctx, c.TenantID, c.ExecutionID, ref)
		if err != nil {
			return nil, err
		}
		items, err := decodeItems(raw)
		if err != nil {
			return nil, fmt.Errorf("runner: decode items of %s: %w", ref.FromNode, err)
		}
		for i := range items {
			items[i].Lineage = nil // lineage refers to the producer's inputs
		}
		in.ports[ref.Port] = append(in.ports[ref.Port], items...)
	}
	return in, nil
}

func errorJSON(err error) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"message": err.Error(), "retryable": sdk.IsRetryable(err)})
	return b
}

// firstInput is the port whose items Param's item index refers to.
func firstInput(n sdk.Node) string {
	if in := n.Describe().Inputs; len(in) > 0 {
		return in[0].Name
	}
	return workflow.PortMain
}

// input implements sdk.Input for a run.
type input struct {
	ports       map[string][]sdk.Item
	params      map[string]expression.Value
	itemPort    string          // item indexes in Param refer to this input port
	vars        map[string]any  // normalized execution variables
	wfState     map[string]any  // workflow state snapshot, numbers as json.Number (wfstate.Reader)
	wfStateNorm map[string]any  // the same, normalized for expressions
	execution   map[string]any  // execution context for expressions
	ctx         context.Context // the run's context (timeout, cancellation)
	tenantID    uuid.UUID
	workflowID  uuid.UUID
	creds       map[string]workflow.CredentialRef // slot -> credential (from the definition)
	slots       []sdk.CredentialSlot              // accepted types per slot
	vault       CredentialResolver
	credMu      sync.Mutex
	resolved    map[string]sdk.Credential
	redact      redactor
	paramSchema *schema.Validator // the node type's parameter schema
	itemMu      sync.Mutex        // Param may be called concurrently
	itemJSON    []map[string]any  // normalized item JSON per index, filled lazily
	info        sdk.ExecutionInfo
	state       json.RawMessage
	resume      *sdk.Resume // set when a suspended run woke
	store       *store.Store
	runID       uuid.UUID
	log         *slog.Logger
	// refs lists per parameter the nodes its expressions read through
	// nodes["<id>"]; pairing resolves them (ADR 0045 step 0).
	refs    map[string][]*graph.Node
	pairing *pairing
}

// Resumed implements sdk.Waker.
func (in *input) Resumed() (sdk.Resume, bool) {
	if in.resume == nil {
		return sdk.Resume{}, false
	}
	return *in.resume, true
}

func (in *input) Items(port string) iter.Seq2[int, sdk.Item] {
	return func(yield func(int, sdk.Item) bool) {
		for i, it := range in.ports[port] {
			if !yield(i, it) {
				return
			}
		}
	}
}

func (in *input) Count(port string) int { return len(in.ports[port]) }

// Param evaluates a parameter for item i of the node's first input port.
// Expression errors are permanent: re-running would fail the same way.
func (in *input) Param(name string, i int) (any, bool, error) {
	v, ok := in.params[name]
	if !ok {
		return nil, false, nil
	}
	if !v.Dynamic() {
		r, _ := v.Eval(expression.Env{})
		return r, true, nil // literals from the definition are already in the value domain
	}
	nodes, err := in.nodesEnv(name, i)
	if err != nil {
		return nil, true, err
	}
	return in.eval(name, v, expression.Env{JSON: in.item(i), Index: i, Vars: in.vars, Execution: in.execution, State: in.wfStateNorm, Nodes: nodes})
}

// nodesEnv resolves the nodes["<id>"] a parameter reads, for item i (-1:
// node-level parameters, which see the first items).
func (in *input) nodesEnv(name string, i int) (map[string]any, error) {
	refs := in.refs[name]
	if len(refs) == 0 {
		return nil, nil
	}
	ctx := in.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return in.pairing.env(ctx, refs, i)
}

// NodeParam evaluates an item-independent parameter: json is empty.
func (in *input) NodeParam(name string) (any, bool, error) {
	v, ok := in.params[name]
	if !ok {
		return nil, false, nil
	}
	if !v.Dynamic() {
		r, _ := v.Eval(expression.Env{})
		return r, true, nil
	}
	nodes, err := in.nodesEnv(name, -1)
	if err != nil {
		return nil, true, err
	}
	return in.eval(name, v, expression.Env{Vars: in.vars, Execution: in.execution, State: in.wfStateNorm, Nodes: nodes})
}

// eval evaluates a dynamic parameter and converts the result into the SDK
// value domain (numbers as json.Number, dates as RFC 3339 strings), so a
// node sees the same types for {{ 5 }} and 5 (ADR 0022).
func (in *input) eval(name string, v expression.Value, env expression.Env) (any, bool, error) {
	r, err := v.Eval(env)
	if err == nil {
		r, err = sdk.Value(r)
	}
	if err != nil {
		return nil, true, sdk.WithCode(sdk.Permanent(fmt.Errorf("parameter %s: %w", name, err)), "expression")
	}
	// Expressions were skipped by the save-time schema check; check the value now.
	if problems := in.paramSchema.Property(name).Validate(r, false); len(problems) > 0 {
		p := problems[0]
		where := name
		if p.Path != "" {
			where += "." + p.Path
		}
		return nil, true, sdk.WithCode(sdk.Permanent(fmt.Errorf("parameter %s: %s", where, p.Message)), "invalid_param")
	}
	return r, true, nil
}

func (in *input) NodeParamInto(name string, dst any) error {
	v, ok, err := in.NodeParam(name)
	if err != nil || !ok {
		return err
	}
	return decodeParam(name, v, dst)
}

// Credential resolves and decrypts the credential of a slot (cached per run)
// and registers its secret values for redaction.
func (in *input) Credential(slot string) (sdk.Credential, error) {
	in.credMu.Lock()
	defer in.credMu.Unlock()
	if c, ok := in.resolved[slot]; ok {
		return c, nil
	}
	ref, ok := in.creds[slot]
	idStr := ref.ID
	if !ok {
		return sdk.Credential{}, sdk.ErrNoCredential
	}
	var accepted []string
	for _, s := range in.slots {
		if s.Name == slot {
			accepted = s.Types
		}
	}
	id, err := uuid.Parse(idStr)
	if err != nil {
		return sdk.Credential{}, sdk.Permanent(fmt.Errorf("credential %s: invalid id %q", slot, idStr))
	}
	if in.vault == nil {
		return sdk.Credential{}, sdk.Permanent(errors.New("credentials are not configured on this worker"))
	}
	res, err := in.vault.ForWorkflow(in.ctx, in.tenantID, in.workflowID, id)
	if err != nil {
		return sdk.Credential{}, sdk.Permanent(fmt.Errorf("credential %s: %w", slot, err))
	}
	if len(accepted) > 0 && !slices.Contains(accepted, res.Credential.Type) {
		return sdk.Credential{}, sdk.Permanent(fmt.Errorf("credential %s has type %s, slot accepts %v", slot, res.Credential.Type, accepted))
	}
	in.redact.add(res.Secrets...)
	if in.resolved == nil {
		in.resolved = map[string]sdk.Credential{}
	}
	in.resolved[slot] = res.Credential
	return res.Credential, nil
}

// item returns the normalized JSON of item i (empty if there is none).
func (in *input) item(i int) map[string]any {
	items := in.ports[in.itemPort]
	if i < 0 || i >= len(items) {
		return map[string]any{}
	}
	in.itemMu.Lock()
	defer in.itemMu.Unlock()
	if in.itemJSON == nil {
		in.itemJSON = make([]map[string]any, len(items))
	}
	if in.itemJSON[i] == nil {
		m, _ := expression.Normalize(items[i].JSON).(map[string]any)
		if m == nil {
			m = map[string]any{}
		}
		in.itemJSON[i] = m
	}
	return in.itemJSON[i]
}

func (in *input) ParamInto(name string, i int, dst any) error {
	v, ok, err := in.Param(name, i)
	if err != nil || !ok {
		return err
	}
	return decodeParam(name, v, dst)
}

func decodeParam(name string, v, dst any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := sdk.DecodeJSON(b, dst); err != nil {
		return fmt.Errorf("parameter %s: %w", name, err)
	}
	return nil
}

func (in *input) Execution() sdk.ExecutionInfo { return in.info }
func (in *input) State() json.RawMessage       { return in.state }
func (in *input) Logger() *slog.Logger         { return in.log }

// WorkflowState implements wfstate.Reader.
func (in *input) WorkflowState() map[string]any { return maps.Clone(in.wfState) }

// SeenKeys implements wfstate.SeenReader; test executions see no keys, so
// fixtures do not depend on what live runs saved (ADR 0040).
func (in *input) SeenKeys(ctx context.Context, scope string, hashes []string) (map[string]bool, error) {
	if in.info.Mode == "test" {
		return map[string]bool{}, nil
	}
	return in.store.SeenKeys(ctx, in.tenantID, in.workflowID, scope, hashes)
}

// output collects a run's results.
type output struct {
	mu       sync.Mutex
	ports    map[string][]sdk.Item
	inputs   map[string]int // item count per input port, for lineage checks
	state    json.RawMessage
	loopDone bool
	response *sdk.Response  // Respond to Webhook
	wait     *sdk.Wait      // sdk.Suspend
	children *children      // subworkflow.Starter
	wfWrites map[string]any // wfstate.Writer
	usage    sdk.Usage      // sdk.RecordUsage, summed
	err      error          // first invalid Emit; fails the run
}

// RecordUsage implements sdk.UsageRecorder; calls add up.
func (o *output) RecordUsage(u sdk.Usage) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.usage.InputTokens += u.InputTokens
	o.usage.OutputTokens += u.OutputTokens
}

// Emit records an item. Lineage must point at items of this run's inputs;
// otherwise the run fails, so invalid references are never stored.
func (o *output) Emit(port string, it sdk.Item) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, ref := range it.Lineage {
		if n, ok := o.inputs[ref.Port]; !ok || ref.Index < 0 || ref.Index >= n {
			if o.err == nil {
				o.err = sdk.Permanent(fmt.Errorf("node emitted an item with invalid lineage %s[%d] on %q", ref.Port, ref.Index, port))
			}
			return
		}
	}
	o.ports[port] = append(o.ports[port], it)
}
func (o *output) SetState(s json.RawMessage) { o.mu.Lock(); o.state = s; o.mu.Unlock() }
func (o *output) LoopDone()                  { o.mu.Lock(); o.loopDone = true; o.mu.Unlock() }

// SetWorkflowState implements wfstate.Writer; later calls add to earlier ones.
func (o *output) SetWorkflowState(writes map[string]any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.wfWrites == nil {
		o.wfWrites = map[string]any{}
	}
	maps.Copy(o.wfWrites, writes)
}

// MarkSeen implements wfstate.SeenWriter: the keys are staged with the
// state writes and saved when the execution succeeds.
func (o *output) MarkSeen(scope string, hashes []string, ttlDays int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.wfWrites == nil {
		o.wfWrites = map[string]any{}
	}
	seen, _ := o.wfWrites[wfstate.SeenWritesKey].(wfstate.SeenWrites)
	if seen == nil {
		seen = wfstate.SeenWrites{}
	}
	seen.Merge(wfstate.SeenWrites{scope: {TTLDays: ttlDays, Keys: hashes}})
	o.wfWrites[wfstate.SeenWritesKey] = seen
}

// Suspend implements sdk.Suspender; the last call counts.
func (o *output) Suspend(w sdk.Wait) { o.mu.Lock(); o.wait = &w; o.mu.Unlock() }

// Respond implements sdk.Responder; the first response of a run is kept.
func (o *output) Respond(r sdk.Response) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.response == nil {
		o.response = &r
	}
}

// Sweeper recovers node runs whose worker disappeared.
type Sweeper struct {
	engine           *Engine
	interval         time.Duration
	maxCrashAttempts int
	log              *slog.Logger
}

// NewSweeper creates a sweeper that runs every interval (default 10s).
func NewSweeper(e *Engine, interval time.Duration, log *slog.Logger) *Sweeper {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	return &Sweeper{engine: e, interval: interval, maxCrashAttempts: 3, log: log.With("component", "sweeper")}
}

// Run sweeps until ctx ends.
func (s *Sweeper) Run(ctx context.Context) error {
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		swept, err := s.engine.store.SweepExpired(ctx, s.maxCrashAttempts, s.engine.Plan)
		if err != nil && ctx.Err() == nil {
			s.log.Error("sweep failed", "err", err)
		}
		for _, r := range swept {
			s.engine.obs.LeaseExpired(string(r.NewStatus))
			s.log.Warn("recovered node run with expired lease", "tenant_id", r.TenantID, "execution_id", r.ExecutionID, "node_run_id", r.NodeRunID, "status", r.NewStatus)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// redactor replaces known secret values (raw and JSON-escaped) with
// "[redacted]" in persisted errors and outputs (ENGINE.md §6.6).
type redactor struct {
	mu      sync.Mutex
	secrets [][]byte
}

// minSecretLen avoids redacting trivially short values everywhere.
const minSecretLen = 4

func (r *redactor) add(secrets ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range secrets {
		if len(s) < minSecretLen {
			continue
		}
		r.secrets = append(r.secrets, []byte(s))
		if esc, _ := json.Marshal(s); len(esc) > 2 && string(esc[1:len(esc)-1]) != s {
			r.secrets = append(r.secrets, esc[1:len(esc)-1])
		}
	}
}

func (r *redactor) bytes(b []byte) []byte {
	if r == nil {
		return b
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.secrets {
		b = bytes.ReplaceAll(b, s, []byte("[redacted]"))
	}
	return b
}
