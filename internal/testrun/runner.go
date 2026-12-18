package testrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/wfstate"
	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/pkg/sdk"
)

// Mode is the execution mode of test runs.
const Mode = "test"

// Result is the outcome of one fixture.
type Result struct {
	Key    string `json:"key"`
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	// Error is set when the fixture could not run (invalid fixture, unsafe
	// nodes, timeout); Failures when it ran and assertions failed.
	Error       string     `json:"error,omitempty"`
	Failures    []Failure  `json:"failures,omitempty"`
	ExecutionID *uuid.UUID `json:"executionId,omitempty"`
	Status      string     `json:"status,omitempty"`
	DurationMs  int64      `json:"durationMs"`
}

// Runner runs fixtures on the engine. Workers (cocon serve) execute the
// runs; the runner starts them and waits.
type Runner struct {
	Store    *store.Store
	Engine   *runner.Engine
	Registry *registry.Registry
	// Poll is the status polling interval (default 100ms).
	Poll time.Duration
}

// Case is one fixture to run against a resolved workflow.
type Case struct {
	Key, Name string
	Fixture   *Fixture
	Prepared  *Prepared
}

// NewCase prepares and validates the test copy of def for a fixture; errors
// describe why the fixture cannot run.
func NewCase(key, name string, def *workflow.Definition, f *Fixture, reg *registry.Registry) (*Case, error) {
	p, err := Prepare(def, f, reg)
	if err != nil {
		return nil, err
	}
	if _, err := graph.Compile(p.Def, reg); err != nil {
		var ve *workflow.ValidationError
		if errors.As(err, &ve) {
			return nil, fmt.Errorf("test copy is invalid: %s", ve.Issues[0].String())
		}
		return nil, fmt.Errorf("test copy is invalid: %w", err)
	}
	return &Case{Key: key, Name: name, Fixture: f, Prepared: p}, nil
}

// Run executes a prepared case in the key's scratch workflow and checks
// its expectations.
func (r *Runner) Run(ctx context.Context, tenantID, projectID, author uuid.UUID, c *Case) Result {
	start := time.Now()
	res := Result{Key: c.Key, Name: c.Name}
	fail := func(err error) Result {
		res.Error = err.Error()
		res.DurationMs = time.Since(start).Milliseconds()
		return res
	}
	timeout, err := c.Fixture.RunTimeout()
	if err != nil {
		return fail(err)
	}
	wf, err := r.Store.ScratchWorkflow(ctx, tenantID, projectID, c.Key)
	if err != nil {
		return fail(err)
	}
	version, err := r.Store.SaveVersionAs(ctx, tenantID, wf, c.Prepared.Def, store.VersionDraftSnapshot, "", "test "+c.Name, author)
	if err != nil {
		return fail(err)
	}
	state, err := wfstate.Check(c.Fixture.State)
	if err != nil {
		return fail(err)
	}
	id, err := r.Engine.Start(ctx, runner.StartRequest{TenantID: tenantID, WorkflowID: wf, VersionID: version,
		TriggerNodeID: c.Fixture.Trigger, Input: c.Fixture.Input, Mode: Mode, State: state})
	if err != nil {
		return fail(err)
	}
	res.ExecutionID = &id

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	status, err := r.wait(waitCtx, tenantID, id)
	if err != nil {
		settle, cancelSettle := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancelSettle()
		_ = r.Engine.Cancel(settle, tenantID, id)
		res.Status, _ = r.wait(settle, tenantID, id)
		if waitCtx.Err() != nil && ctx.Err() == nil {
			return fail(fmt.Errorf("timed out after %s", timeout))
		}
		return fail(err)
	}
	res.Status = status
	obs, err := r.observe(context.WithoutCancel(ctx), tenantID, id)
	if err != nil {
		return fail(err)
	}
	res.Failures = Check(c.Fixture.Expect, obs)
	res.Passed = len(res.Failures) == 0
	res.DurationMs = time.Since(start).Milliseconds()
	return res
}

// wait polls until the execution has finished. Durable waits are woken by
// the server's scheduler, so "waiting" is not final here.
func (r *Runner) wait(ctx context.Context, tenantID, id uuid.UUID) (string, error) {
	poll := r.Poll
	if poll <= 0 {
		poll = 100 * time.Millisecond
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		ex, err := r.Store.Execution(ctx, tenantID, id)
		if err != nil {
			return "", err
		}
		if ex.Status != "running" && ex.Status != "waiting" {
			return ex.Status, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-t.C:
		}
	}
}

func (r *Runner) observe(ctx context.Context, tenantID, id uuid.UUID) (Observed, error) {
	ex, err := r.Store.Execution(ctx, tenantID, id)
	if err != nil {
		return Observed{}, err
	}
	runs, err := r.Store.NodeRuns(ctx, tenantID, id)
	if err != nil {
		return Observed{}, err
	}
	o := Observed{Status: ex.Status, Error: errorMessage(ex.Error), Nodes: map[string]*ObservedNode{}}
	stateJSON := ex.State
	if len(ex.StateAfter) > 0 {
		stateJSON = ex.StateAfter
	}
	if err := sdk.DecodeJSON(stateJSON, &o.State); err != nil {
		return Observed{}, fmt.Errorf("decode state: %w", err)
	}
	for _, run := range runs {
		n := o.Nodes[run.NodeID]
		if n == nil {
			n = &ObservedNode{Outputs: map[string][]map[string]any{}}
			o.Nodes[run.NodeID] = n
		}
		if run.Status != "skipped" {
			n.Ran = true
		}
		if msg := errorMessage(run.Error); msg != "" {
			n.Errors = append(n.Errors, msg)
		}
		for port, count := range run.ItemCounts {
			if count == 0 {
				continue
			}
			items, err := r.items(ctx, tenantID, id, run, port)
			if err != nil {
				return Observed{}, err
			}
			n.Outputs[port] = append(n.Outputs[port], items...)
		}
	}
	return o, nil
}

func (r *Runner) items(ctx context.Context, tenantID, id uuid.UUID, run store.NodeRunSummary, port string) ([]map[string]any, error) {
	raw, err := r.Store.LoadOutputItems(ctx, tenantID, id, store.InputRef{FromNode: run.NodeID, FromScope: run.Scope, FromPort: port})
	if err != nil {
		return nil, err
	}
	items, err := decodeObserved(raw)
	if err != nil {
		return nil, fmt.Errorf("decode output of %s.%s: %w", run.NodeID, port, err)
	}
	return items, nil
}

// decodeObserved decodes stored items; binary data references become the
// item's $binary field.
func decodeObserved(raw []byte) ([]map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var items []struct {
		JSON   map[string]any     `json:"json"`
		Binary map[string]blobRef `json:"binary"`
	}
	if err := dec.Decode(&items); err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i] = it.JSON
		if out[i] == nil {
			out[i] = map[string]any{}
		}
		if len(it.Binary) > 0 {
			out[i][BinaryKey] = observedBinary(it.Binary)
		}
	}
	return out, nil
}

// errorMessage returns the message of a stored error ({"message": …}) or
// the raw JSON.
func errorMessage(raw []byte) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Message != "" {
		return e.Message
	}
	return string(raw)
}
