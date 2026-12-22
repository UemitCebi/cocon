// Package runner executes workflows: it starts executions, runs node runs on
// workers (claim → execute → commit) and recovers crashed work (ENGINE.md §5).
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/engine/planner"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/tracing"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
)

// Engine holds what starting, planning and executing need: the store, the
// node registry and a cache of compiled graphs.
type Engine struct {
	store    *store.Store
	registry *registry.Registry
	vault    CredentialResolver // nil: credentials unavailable
	mu       sync.Mutex
	graphs   map[graphKey]*graph.Graph
	obs      Observer
	// publicURL is the API's external base URL, for execution.resumeUrl.
	publicURL string
}

// CredentialResolver decrypts credentials for a workflow's runs
// (implemented by credential.Vault).
type CredentialResolver interface {
	ForWorkflow(ctx context.Context, tenantID, workflowID, id uuid.UUID) (credential.Resolved, error)
}

type graphKey struct {
	workflowID uuid.UUID
	versionID  string
}

// New creates an Engine.
// vault may be nil; nodes that use credentials then fail.
func New(st *store.Store, reg *registry.Registry, vault CredentialResolver) *Engine {
	return &Engine{store: st, registry: reg, vault: vault, graphs: map[graphKey]*graph.Graph{}, obs: nopObserver{}, publicURL: "http://localhost:8080"}
}

// SetPublicURL sets the API's external base URL used in resume URLs
// (default http://localhost:8080).
func (e *Engine) SetPublicURL(u string) { e.publicURL = strings.TrimRight(u, "/") }

// resumeURL is the base of an execution's public resume URL; the waiting
// node's id is appended.
func (e *Engine) resumeURL(executionID uuid.UUID, token string) string {
	if token == "" {
		return ""
	}
	return e.publicURL + "/v1/resume/" + executionID.String() + "/" + token
}

// Graph returns the compiled graph of a version. Versions are immutable, so
// compiled graphs are cached forever (per process).
func (e *Engine) Graph(ctx context.Context, tenantID, workflowID uuid.UUID, versionID string) (*graph.Graph, error) {
	key := graphKey{workflowID, versionID}
	e.mu.Lock()
	g, ok := e.graphs[key]
	e.mu.Unlock()
	if ok {
		return g, nil
	}
	def, err := e.store.LoadDefinition(ctx, tenantID, workflowID, versionID)
	if err != nil {
		return nil, err
	}
	g, err = graph.Compile(def, e.registry)
	if err != nil {
		return nil, fmt.Errorf("runner: compile %s: %w", versionID, err)
	}
	e.mu.Lock()
	e.graphs[key] = g
	e.mu.Unlock()
	return g, nil
}

// Plan is the store.PlanFunc backed by the cached graphs.
func (e *Engine) Plan(ctx context.Context, ref store.ExecutionRef, st planner.State) ([]planner.Action, error) {
	g, err := e.Graph(ctx, ref.TenantID, ref.WorkflowID, ref.VersionID)
	if err != nil {
		return nil, err
	}
	return planner.Plan(g, st), nil
}

// StartRequest starts an execution of a stored version.
type StartRequest struct {
	TenantID   uuid.UUID
	WorkflowID uuid.UUID
	VersionID  string
	// TriggerNodeID selects the trigger; empty means the only manual trigger.
	TriggerNodeID string
	// Input is the trigger payload: a JSON object (one item) or an array of
	// objects (one item each). Empty means one empty item.
	Input json.RawMessage
	Mode  string // default "manual"
	// ExecutionID is the id of the new execution; zero generates one.
	ExecutionID uuid.UUID
	// DedupKey deduplicates webhook deliveries (store.DuplicateError).
	DedupKey string
	// Items, if set, are the trigger items instead of Input; they may
	// reference binary data of the tenant.
	Items []sdk.Item // State is the workflow state snapshot of a test execution (ADR 0032).
	State json.RawMessage
	// Trace links an agent action to its trace (ADR 0045).
	Trace *store.TraceCall
}

// ErrInvalidInput reports an unusable trigger payload.
var ErrInvalidInput = errors.New("runner: input must be a JSON object or an array of objects")

// ErrTrigger reports a missing or ambiguous trigger for a start request.
var ErrTrigger = errors.New("runner: cannot pick the trigger")

// Start validates the request, creates the execution and plans its first runs.
func (e *Engine) Start(ctx context.Context, r StartRequest) (_ uuid.UUID, err error) {
	if r.ExecutionID == uuid.Nil {
		r.ExecutionID = uuid.Must(uuid.NewV7())
	}
	if r.Mode == "" {
		r.Mode = "manual"
	}
	ctx, span := startExecutionSpan(ctx, r.TenantID, r.WorkflowID, r.ExecutionID, r.VersionID, r.Mode)
	defer func() { endSpan(span, err) }()
	p, err := e.startParams(ctx, r)
	if err != nil {
		return uuid.Nil, err
	}
	if err := e.store.StartExecution(ctx, p, e.Plan); err != nil {
		return uuid.Nil, err
	}
	return r.ExecutionID, nil
}

// startParams validates a start request (ExecutionID and Mode set) and
// builds the stored execution: trigger, items and vars.
func (e *Engine) startParams(ctx context.Context, r StartRequest) (store.StartParams, error) {
	g, err := e.Graph(ctx, r.TenantID, r.WorkflowID, r.VersionID)
	if err != nil {
		return store.StartParams{}, err
	}
	trigger, err := pickTrigger(g, r.TriggerNodeID)
	if err != nil {
		return store.StartParams{}, err
	}
	var items json.RawMessage
	var count int
	if r.Items != nil {
		items, err = encodeItems(r.Items)
		count = len(r.Items)
	} else {
		items, count, err = triggerItems(r.Input)
	}
	if err != nil {
		return store.StartParams{}, err
	}
	vars, jerr := json.Marshal(g.Settings.Vars)
	if jerr != nil || g.Settings.Vars == nil {
		vars = []byte(`{}`)
	}
	p := store.StartParams{
		ExecutionID: r.ExecutionID, TenantID: r.TenantID, WorkflowID: r.WorkflowID, VersionID: r.VersionID, Mode: r.Mode, Vars: vars,
		TriggerNodeID: trigger.ID, TriggerOutput: store.Output{Port: workflow.PortMain, Items: items, Count: count, Schema: inferSchema(items)},
		Traceparent: tracing.Traceparent(ctx), DedupKey: r.DedupKey, State: r.State, Trace: r.Trace,
	}
	if err := e.checkBlobs(ctx, &p, blobIDs(r.Items)); err != nil {
		return store.StartParams{}, err
	}
	return p, nil
}

// FireSchedule starts the execution of a due schedule, unless another
// scheduler claimed it or the overlap policy skips it. The trigger item has
// scheduledAt (the due run time), firedAt and timezone.
func (e *Engine) FireSchedule(ctx context.Context, d store.DueSchedule) (store.FireOutcome, error) {
	var span trace.Span
	defer func() {
		if span != nil {
			span.End()
		}
	}()
	return e.store.FireSchedule(ctx, d, func(f store.Firing) (store.StartParams, error) {
		id := uuid.Must(uuid.NewV7())
		var sctx context.Context
		sctx, span = startExecutionSpan(ctx, d.TenantID, d.WorkflowID, id, f.VersionID, "schedule")
		input, _ := json.Marshal(map[string]any{ // strings only: cannot fail
			"scheduledAt": f.Due.UTC().Format(time.RFC3339), "firedAt": time.Now().UTC().Format(time.RFC3339Nano), "timezone": f.Timezone,
		})
		return e.startParams(sctx, StartRequest{TenantID: d.TenantID, WorkflowID: d.WorkflowID, VersionID: f.VersionID,
			TriggerNodeID: d.NodeID, Input: input, Mode: "schedule", ExecutionID: id})
	}, e.Plan)
}

// ErrorTriggerType is the node type an error workflow starts at.
const ErrorTriggerType = "core.errorTrigger"

// FireErrorTrigger starts the error workflow of a failed execution (ADR
// 0024) at its Error Trigger node. It returns uuid.Nil if another scheduler
// claimed the trigger; a store.ErrErrorWorkflow error means the error
// workflow cannot be started, which is recorded and not retried.
func (e *Engine) FireErrorTrigger(ctx context.Context, d store.DueErrorTrigger) (uuid.UUID, error) {
	var span trace.Span
	defer func() {
		if span != nil {
			span.End()
		}
	}()
	return e.store.FireErrorTrigger(ctx, d, func(f store.ErrorFiring) (store.StartParams, error) {
		id := uuid.Must(uuid.NewV7())
		var sctx context.Context
		sctx, span = startExecutionSpan(ctx, d.TenantID, f.WorkflowID, id, f.VersionID, "error")
		g, err := e.Graph(sctx, d.TenantID, f.WorkflowID, f.VersionID)
		if err != nil {
			return store.StartParams{}, err
		}
		var trig *graph.Node
		for _, t := range g.Triggers {
			if t.Type.Name == ErrorTriggerType {
				if trig != nil {
					return store.StartParams{}, fmt.Errorf("%w: workflow has several error triggers", ErrTrigger)
				}
				trig = t
			}
		}
		if trig == nil {
			return store.StartParams{}, fmt.Errorf("%w: workflow has no error trigger", ErrTrigger)
		}
		input, err := json.Marshal(map[string]any{"execution": e.failedInput(f.Failed),
			"workflow": map[string]any{"id": f.Failed.WorkflowID.String(), "name": f.Failed.WorkflowName}})
		if err != nil {
			return store.StartParams{}, err
		}
		return e.startParams(sctx, StartRequest{TenantID: d.TenantID, WorkflowID: f.WorkflowID, VersionID: f.VersionID,
			TriggerNodeID: trig.ID, Input: input, Mode: "error", ExecutionID: id})
	}, e.Plan)
}

// FireRegressionNotice starts a project's notification workflow about a
// workflow that was flagged as regressed (ADR 0045 step 4). Its results are
// those of FireErrorTrigger, with store.ErrNotifyWorkflow.
func (e *Engine) FireRegressionNotice(ctx context.Context, d store.DueRegressionNotice) (uuid.UUID, error) {
	var span trace.Span
	defer func() {
		if span != nil {
			span.End()
		}
	}()
	return e.store.FireRegressionNotice(ctx, d, func(f store.RegressionFiring) (store.StartParams, error) {
		id := uuid.Must(uuid.NewV7())
		var sctx context.Context
		sctx, span = startExecutionSpan(ctx, d.TenantID, f.WorkflowID, id, f.VersionID, "regression")
		input, err := json.Marshal(map[string]any{"regression": map[string]any{"task": f.Task, "failures": f.Failures},
			"execution": e.failedInput(f.Failed),
			"workflow":  map[string]any{"id": f.Failed.WorkflowID.String(), "name": f.Failed.WorkflowName, "key": f.WorkflowKey}})
		if err != nil {
			return store.StartParams{}, err
		}
		return e.startParams(sctx, StartRequest{TenantID: d.TenantID, WorkflowID: f.WorkflowID, VersionID: f.VersionID,
			Input: input, Mode: "regression", ExecutionID: id})
	}, e.Plan)
}

// failedInput describes a failed execution to the workflow started for it.
func (e *Engine) failedInput(f store.FailedExecution) map[string]any {
	failed := map[string]any{
		"id": f.ID.String(), "workflowId": f.WorkflowID.String(), "versionId": f.VersionID,
		"mode": f.Mode, "error": nil, "lastNodeExecuted": f.LastNode,
	}
	if f.Error != nil {
		failed["error"] = json.RawMessage(f.Error)
	}
	if e.publicURL != "" {
		failed["url"] = e.publicURL + "/v1/executions/" + f.ID.String()
	}
	return failed
}

// Cancel requests cancellation of a running execution.
// Its live sub-workflow executions are cancelled too, after the commit.
func (e *Engine) Cancel(ctx context.Context, tenantID, executionID uuid.UUID) error {
	if err := e.store.CancelExecution(ctx, tenantID, executionID, e.Plan); err != nil {
		return err
	}
	return e.cancelChildren(ctx, tenantID, executionID)
}

// ErrRetryNode reports a node that cannot be retried from.
var ErrRetryNode = errors.New("runner: cannot retry from this node")

// Retry starts a new execution of a finished one that reruns fromNode and
// everything downstream of it (ENGINE.md §5.8). Completed runs of all other
// nodes are reused; nodes that failed or never ran are planned again.
func (e *Engine) Retry(ctx context.Context, tenantID, executionID uuid.UUID, fromNode string) (_ uuid.UUID, err error) {
	ex, err := e.store.Execution(ctx, tenantID, executionID)
	if err != nil {
		return uuid.Nil, err
	}
	g, err := e.Graph(ctx, tenantID, ex.WorkflowID, ex.VersionID)
	if err != nil {
		return uuid.Nil, err
	}
	x, ok := g.Node(fromNode)
	switch {
	case !ok:
		return uuid.Nil, fmt.Errorf("%w: %q is not a node of this workflow version", ErrRetryNode, fromNode)
	case x.Kind == workflow.KindTrigger:
		return uuid.Nil, fmt.Errorf("%w: %q is a trigger; start a new execution instead", ErrRetryNode, fromNode)
	case x.Loop != nil:
		return uuid.Nil, fmt.Errorf("%w: %q is inside the loop %q; retry from the loop node", ErrRetryNode, fromNode, x.Loop.ID)
	}
	down := Downstream(x)
	var keep []string
	for _, n := range g.Nodes {
		if !down[n.ID] {
			keep = append(keep, n.ID)
		}
	}
	id := uuid.Must(uuid.NewV7())
	ctx, span := startExecutionSpan(ctx, tenantID, ex.WorkflowID, id, ex.VersionID, "retry")
	span.SetAttributes(attrRetryOf.String(executionID.String()), attrNodeID.String(fromNode))
	defer func() { endSpan(span, err) }()
	err = e.store.RetryExecution(ctx, store.RetryParams{TenantID: tenantID, OriginalID: executionID, RetryID: id, KeepNodes: keep,
		Traceparent: tracing.Traceparent(ctx)}, e.Plan)
	if err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// Downstream returns x and every node reachable from it along connections
// (loop bodies included).
func Downstream(x *graph.Node) map[string]bool {
	seen := map[string]bool{x.ID: true}
	stack := []*graph.Node{x}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, edges := range n.Out {
			for _, edge := range edges {
				if to := edge.To; !seen[to.ID] {
					seen[to.ID] = true
					stack = append(stack, to)
				}
			}
		}
	}
	return seen
}

func pickTrigger(g *graph.Graph, id string) (*graph.Node, error) {
	if id != "" {
		n, ok := g.Node(id)
		if !ok || n.Kind != workflow.KindTrigger {
			return nil, fmt.Errorf("%w: %q is not a trigger node of this workflow", ErrTrigger, id)
		}
		return n, nil
	}
	var manual []*graph.Node
	for _, t := range g.Triggers {
		if t.Type.Name == "core.manualTrigger" {
			manual = append(manual, t)
		}
	}
	if len(manual) != 1 {
		return nil, fmt.Errorf("%w: workflow has %d manual triggers; name the trigger to start", ErrTrigger, len(manual))
	}
	return manual[0], nil
}

// triggerItems converts the payload to the persisted items array.
func triggerItems(input json.RawMessage) (json.RawMessage, int, error) {
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	var objs []map[string]any
	var single map[string]any
	if err := sdk.DecodeJSON(input, &single); err == nil && single != nil {
		objs = []map[string]any{single}
	} else if err := sdk.DecodeJSON(input, &objs); err != nil {
		return nil, 0, ErrInvalidInput
	}
	items := make([]sdk.Item, len(objs))
	for i, o := range objs {
		if o == nil {
			return nil, 0, ErrInvalidInput
		}
		items[i] = sdk.Item{JSON: o}
	}
	b, err := json.Marshal(items)
	return b, len(items), err
}
