package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/deploy"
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
	Key     string          `json:"key"`
	Name    string          `json:"name"`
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
			results[i] = tr.Run(r.Context(), p.TenantID, project, p.UserID, c)
		})
	}
	wg.Wait()
	report := TestReport{Passed: true, Results: results}
	for _, res := range results {
		report.Passed = report.Passed && res.Passed
	}
	writeJSON(w, http.StatusOK, report)
}
