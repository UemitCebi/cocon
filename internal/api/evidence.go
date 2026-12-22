package api

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/crystallize"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/internal/testrun"
	"cocon.xebi.io/internal/workflow"
)

// Evidence is what a person sees next to an agent's publish request (ADR
// 0045 step 3): the traces the workflow was made from and the results of
// fixtures that cocon ran against the draft. It holds results, not data.
type Evidence struct {
	Task     string            `json:"task,omitempty"`
	Traces   []TraceEvidence   `json:"traces"`
	Fixtures []FixtureEvidence `json:"fixtures"`
}

// Trace evidence statuses besides a trace's own.
const (
	traceNotFound  = "not_found"  // another server's trace, or a made-up one
	traceOtherTask = "other_task" // exists, but not for this task
)

// TraceEvidence is one trace the draft declares.
type TraceEvidence struct {
	ID         string      `json:"id"`
	Status     string      `json:"status"`
	Note       *string     `json:"note,omitempty"`
	EndedAt    *time.Time  `json:"endedAt,omitempty"`
	Executions []uuid.UUID `json:"executions,omitempty"`
}

// FixtureEvidence is one fixture run.
type FixtureEvidence struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	// Trace is the trace the fixture says it was made from; Recorded: its
	// pinned outputs are exactly what that trace recorded.
	Trace       *uuid.UUID `json:"trace,omitempty"`
	Recorded    bool       `json:"recorded"`
	Error       string     `json:"error,omitempty"`
	Failed      []string   `json:"failed,omitempty"` // node or node.port
	ExecutionID *uuid.UUID `json:"executionId,omitempty"`
}

// checkEvidence checks the fixtures of a publish request.
func checkEvidence(p auth.Principal, row sqlcgen.Workflow, fixtures []TestFixture) error {
	switch {
	case len(fixtures) > 0 && !p.IsAgent():
		return &badRequest{msg: "fixtures are evidence for a publish request of an agent; run them with the tests endpoint"}
	case len(fixtures) > crystallize.MaxTraces:
		return &badRequest{msg: "at most 20 fixtures as evidence"}
	}
	for _, f := range fixtures {
		if f.Name == "" || len(f.Name) > 200 {
			return &badRequest{msg: "a fixture needs a name of at most 200 characters"}
		}
		if f.Key != "" && f.Key != row.Key.String {
			return &badRequest{msg: "fixture " + f.Name + " is for " + f.Key + ", not for this workflow"}
		}
	}
	return nil
}

// evidence collects the evidence of a publish request; nil without any.
func (h *handlers) evidence(ctx context.Context, p auth.Principal, row sqlcgen.Workflow, def *workflow.Definition, fixtures []TestFixture) (*Evidence, error) {
	from := def.CrystallizedFrom
	if from == nil && len(fixtures) == 0 {
		return nil, nil
	}
	ev := &Evidence{Traces: []TraceEvidence{}, Fixtures: []FixtureEvidence{}}
	declared := map[uuid.UUID]store.Trace{}
	if from != nil {
		ev.Task = from.Task
		ids := make([]uuid.UUID, 0, len(from.Traces))
		for _, s := range from.Traces {
			if id, err := uuid.Parse(s); err == nil {
				ids = append(ids, id)
			}
		}
		found, err := h.store.TracesByID(ctx, p.TenantID, row.ProjectID, ids)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			te := TraceEvidence{ID: id.String(), Status: traceNotFound}
			if i := slices.IndexFunc(found, func(t store.Trace) bool { return t.ID == id }); i >= 0 {
				t, execs, err := h.store.Trace(ctx, p.TenantID, id)
				if err != nil {
					return nil, err
				}
				te.Status, te.Note, te.EndedAt, te.Executions = t.Status, t.Note, t.EndedAt, execs
				if t.Task != from.Task {
					te.Status = traceOtherTask
				} else if t.Status == store.TraceSucceeded {
					declared[id] = t
				}
			}
			ev.Traces = append(ev.Traces, te)
		}
	}
	err := h.fixtureEvidence(ctx, p, row, def, fixtures, declared, ev)
	return ev, err
}

// fixtureEvidence runs the fixtures against the draft. The agent's own word
// that they pass is no evidence, so cocon runs them itself.
func (h *handlers) fixtureEvidence(ctx context.Context, p auth.Principal, row sqlcgen.Workflow, def *workflow.Definition, fixtures []TestFixture,
	declared map[uuid.UUID]store.Trace, ev *Evidence) error {
	key := row.Key.String
	if key == "" {
		key = row.ID.String()
	}
	_, creds, err := h.store.DeployState(ctx, p.TenantID, row.ProjectID)
	if err != nil {
		return err
	}
	cases := make([]*testrun.Case, len(fixtures))
	results := make([]testrun.Result, len(fixtures))
	recorded := make([]bool, len(fixtures))
	for i, fx := range fixtures {
		f, err := testrun.ParseFixture(fx.Fixture)
		var c *testrun.Case
		if err == nil {
			c, err = testrun.NewCase(key, fx.Name, def, f, h.registry)
		}
		switch {
		case err != nil:
			results[i].Error = err.Error()
			continue
		case len(f.Live) > 0 || c.Prepared.UsesCredentials:
			results[i].Error = "evidence must not reach other systems: pin every node with side effects or credentials"
			continue
		}
		cases[i] = c
		if fx.Trace == nil {
			continue
		}
		if t, ok := declared[*fx.Trace]; ok {
			lt, err := h.loadTrace(ctx, p.TenantID, t, creds)
			if err != nil {
				return err
			}
			recorded[i] = crystallize.Recorded(f, lt)
		}
	}
	h.runCases(ctx, p, row.ProjectID, cases, results)
	for i, fx := range fixtures {
		fe := FixtureEvidence{Name: fx.Name, Passed: results[i].Passed, Trace: fx.Trace, Recorded: recorded[i], Error: truncate(results[i].Error, 300),
			ExecutionID: results[i].ExecutionID}
		for _, f := range results[i].Failures { // where, not what: messages hold data
			at := f.Node
			if f.Port != "" {
				at += "." + f.Port
			}
			if at == "" {
				at = "execution"
			}
			fe.Failed = append(fe.Failed, at)
		}
		ev.Fixtures = append(ev.Fixtures, fe)
	}
	return nil
}
