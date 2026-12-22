package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/deploy"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/testrun"
)

// Limits of a test request.
const (
	maxTestFixtures = 100
	// testParallelism bounds the fixtures of one request that run at once.
	testParallelism = 8
)

// TestFixture is one fixture of a test request.
type TestFixture struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	// Trace is the trace a proposal made the fixture from (ADR 0045); it
	// matters only as evidence of a publish request.
	Trace   *uuid.UUID      `json:"trace,omitempty"`
	Fixture json.RawMessage `json:"fixture"`
}

// TestRequest carries workflows in source form and the fixtures to run
// against them (ADR 0028).
type TestRequest struct {
	Workflows []deploy.Item `json:"workflows"`
	Fixtures  []TestFixture `json:"fixtures"`
}

// TestReport is the outcome of a test request.
type TestReport struct {
	Passed  bool             `json:"passed"`
	Results []testrun.Result `json:"results"`
}

// runTests runs fixtures against workflows resolved like a deploy, without
// deploying them: each runs in the key's hidden scratch workflow.
func (h *handlers) runTests(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	project, err := pathID(r, "id")
	var req TestRequest
	if err == nil {
		err = decodeLimit(r, &req, maxDeployBody)
	}
	if err == nil {
		_, err = h.auth.Authorize(r.Context(), p, project, auth.WorkflowWrite)
	}
	if err == nil && (len(req.Fixtures) == 0 || len(req.Fixtures) > maxTestFixtures) {
		err = &badRequest{msg: "a test request needs 1 to 100 fixtures"}
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	current, creds, err := h.store.DeployState(r.Context(), p.TenantID, project)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	plan, err := deploy.MakePlan(deploy.Request{Workflows: req.Workflows, DryRun: true}, current, creds, h.issuesOf)
	if errors.Is(err, deploy.ErrBadRequest) {
		h.fail(w, r, &badRequest{msg: err.Error()})
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !plan.Valid {
		writeJSON(w, http.StatusUnprocessableEntity, struct {
			apiError
			Plan *deploy.Plan `json:"plan"`
		}{apiError{Code: "invalid_workflow", Message: "some workflows have validation errors"}, plan})
		return
	}
	byKey := map[string]deploy.Entry{}
	for _, e := range plan.Entries {
		byKey[e.Key] = e
	}

	results := make([]testrun.Result, len(req.Fixtures))
	cases := make([]*testrun.Case, len(req.Fixtures))
	var mayUseCreds *bool
	for i, fx := range req.Fixtures {
		results[i] = testrun.Result{Key: fx.Key, Name: fx.Name}
		e, ok := byKey[fx.Key]
		var c *testrun.Case
		switch {
		case fx.Name == "" || len(fx.Name) > 200:
			err = errors.New("a fixture needs a name of at most 200 characters")
		case !ok:
			err = errors.New("no workflow with this key in the request")
		default:
			var f *testrun.Fixture
			if f, err = testrun.ParseFixture(fx.Fixture); err == nil {
				c, err = testrun.NewCase(fx.Key, fx.Name, e.Def, f, h.registry)
			}
		}
		if err == nil && p.IsAgent() && len(c.Fixture.Live) > 0 {
			err = h.agentMayRunLive(r, p, project, e)
		}
		if err == nil && c.Prepared.UsesCredentials {
			if mayUseCreds == nil {
				_, aerr := h.auth.Authorize(r.Context(), p, project, auth.CredentialUse)
				allowed := aerr == nil
				mayUseCreds = &allowed
			}
			if !*mayUseCreds {
				err = errors.New("nodes that run for real use credentials; this needs the credential:use permission")
			}
		}
		if err != nil {
			results[i].Error = err.Error()
			continue
		}
		cases[i] = c
	}

	h.runCases(r.Context(), p, project, cases, results)
	report := TestReport{Passed: true, Results: results}
	for _, res := range results {
		report.Passed = report.Passed && res.Passed
	}
	writeJSON(w, http.StatusOK, report)
}

// runCases runs prepared fixtures in parallel and fills in their results;
// a nil case keeps the result it has.
func (h *handlers) runCases(ctx context.Context, p auth.Principal, project uuid.UUID, cases []*testrun.Case, results []testrun.Result) {
	tr := &testrun.Runner{Store: h.store, Engine: h.engine, Registry: h.registry}
	sem := make(chan struct{}, testParallelism)
	var wg sync.WaitGroup
	for i, c := range cases {
		if c == nil {
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = tr.Run(ctx, p.TenantID, project, p.UserID, c)
		})
	}
	wg.Wait()
}

// RecordedFixture is a fixture made from an execution.
type RecordedFixture struct {
	// Key is the workflow's key (null if it has none).
	Key      *string          `json:"key"`
	Fixture  *testrun.Fixture `json:"fixture"`
	Warnings []string         `json:"warnings"`
}

// recordFixture turns a finished execution into a fixture (ADR 0028). The
// fixture holds the execution's data, so it needs execution:read.
func (h *handlers) recordFixture(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	ex, err := h.executionFor(r, p, auth.ExecutionRead)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	wf, err := h.store.Workflow(r.Context(), p.TenantID, ex.WorkflowID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	rec, err := testrun.Record(r.Context(), h.store, h.registry, p.TenantID, ex)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := RecordedFixture{Fixture: rec.Fixture, Warnings: rec.Warnings}
	if wf.Key.Valid {
		out.Key = &wf.Key.String
	}
	writeJSON(w, http.StatusOK, out)
}

// agentMayRunLive decides whether an agent token may let a fixture's nodes
// with side effects run for real: only where it could run the workflow
// without a person anyway. It needs invoke for the workflow, and no run
// approval policy may cover it, or tests would bypass the policy
// (ADR 0031).
func (h *handlers) agentMayRunLive(r *http.Request, p auth.Principal, project uuid.UUID, e deploy.Entry) error {
	if !p.Scope.Has(auth.CapInvoke) {
		return errors.New(`"live" nodes cause real side effects, which needs the invoke capability; pin them instead`)
	}
	pol, ok, err := h.store.ApprovalPolicyFor(r.Context(), p.TenantID, project, store.ApprovalRun)
	if err != nil {
		return err
	}
	if e.Draft == deploy.Create {
		// A new workflow is on no invoke list, and only a policy for all
		// workflows covers it.
		if len(p.Scope.Workflows) > 0 || (ok && len(pol.Workflows) == 0) {
			return errors.New(`"live" nodes of a new workflow need the right to run every workflow without approval; pin them instead`)
		}
		return nil
	}
	if !p.MayInvoke(e.WorkflowID) {
		return errors.New(`"live" nodes cause real side effects, and this token may not run this workflow; pin them instead`)
	}
	if ok && pol.Covers(e.WorkflowID) {
		return errors.New(`a run approval policy covers this workflow, so its side effects need a person: "live" nodes are refused to agents; pin them instead`)
	}
	return nil
}
