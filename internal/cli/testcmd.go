package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/testrun"
	"cocon.xebi.io/internal/workflow"
)

// fixtureResult is the offline check of one fixture.
type fixtureResult struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Error string `json:"error,omitempty"`
}

// checkFixtures parses every fixture and prepares its test copy against the
// valid workflows (defs, resolved to placeholders): unknown nodes and
// unpinned side effects are found without a server.
func checkFixtures(r *repo, defs map[string]*workflow.Definition, reg *registry.Registry) []fixtureResult {
	out := make([]fixtureResult, 0, len(r.fixtures))
	for _, fx := range r.fixtures {
		res := fixtureResult{Key: fx.Key, Name: fx.Name}
		f, err := testrun.ParseFixture(fx.Data)
		if err == nil {
			if def := defs[fx.Key]; def != nil {
				_, err = testrun.NewCase(fx.Key, fx.Name, def, f, reg)
			}
		}
		if err != nil {
			res.Error = err.Error()
		}
		out = append(out, res)
	}
	return out
}

type testFlags struct {
	repoFlags
	key string
}

func newTestCmd() *cobra.Command {
	var f testFlags
	cmd := &cobra.Command{
		Use:   "test [dir]",
		Short: "Run the repository's test fixtures (tests/<key>/<name>.json) on the server",
		Long: `Test sends the repository's workflows and fixtures to the server, which runs
every fixture against the workflow files as they are, without deploying
them (ADR 0028). Pinned nodes emit their fixture items instead of running;
nodes with side effects must be pinned or listed in "live". Test prints PASS
or FAIL per fixture and exits 1 if any fixture failed.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return testRepo(cmd.Context(), cmd.OutOrStdout(), dirArg(args), f)
		},
	}
	f.add(cmd, true)
	cmd.Flags().StringVar(&f.key, "key", "", "only run the fixtures of this workflow key")
	return cmd
}

type testRequest struct {
	Workflows any           `json:"workflows"`
	Fixtures  []testFixture `json:"fixtures"`
}

type testFixture struct {
	Key     string          `json:"key"`
	Name    string          `json:"name"`
	Fixture json.RawMessage `json:"fixture"`
}

type testReport struct {
	Passed  bool             `json:"passed"`
	Results []testrun.Result `json:"results"`
}

func testRepo(ctx context.Context, w io.Writer, dir string, f testFlags) error {
	r, err := loadRepo(dir)
	if err != nil {
		return err
	}
	req := testRequest{Workflows: r.items}
	for _, fx := range r.fixtures {
		if f.key == "" || fx.Key == f.key {
			req.Fixtures = append(req.Fixtures, testFixture{Key: fx.Key, Name: fx.Name, Fixture: fx.Data})
		}
	}
	if len(req.Fixtures) == 0 {
		return fmt.Errorf("no fixtures in %s/%s", dir, testsDir)
	}
	c, err := newAPIClient(f.url)
	if err != nil {
		return err
	}
	c.http.Timeout = 30 * time.Minute // fixtures may run for minutes
	pid, err := c.projectID(ctx, cmpOr(f.project, r.manifest.Project))
	if err != nil {
		return err
	}
	var rep testReport
	err = c.do(ctx, "POST", "/v1/projects/"+pid+"/tests", req, &rep)
	var ae *apiError
	if errors.As(err, &ae) && ae.Status == 422 {
		var body struct {
			Plan struct {
				Entries []struct {
					Key    string          `json:"key"`
					Issues workflow.Issues `json:"issues"`
				} `json:"workflows"`
			} `json:"plan"`
		}
		if json.Unmarshal(ae.Body, &body) == nil {
			for _, e := range body.Plan.Entries {
				if len(e.Issues) > 0 {
					fmt.Fprintf(w, "%s:\n", e.Key)
					printIssues(w, e.Issues)
				}
			}
		}
		return errors.New("some workflows are invalid; no fixture was run")
	}
	if err != nil {
		return err
	}
	if err := printReport(w, f.output, &rep); err != nil {
		return err
	}
	if !rep.Passed {
		return errors.New("some fixtures failed")
	}
	return nil
}

func printReport(w io.Writer, output string, rep *testReport) error {
	if output == "json" {
		return writeIndented(w, rep)
	}
	failed := 0
	for _, res := range rep.Results {
		status := "PASS"
		if !res.Passed {
			status = "FAIL"
			failed++
		}
		fmt.Fprintf(w, "%s  %s/%s (%dms)\n", status, res.Key, res.Name, res.DurationMs)
		if res.Error != "" {
			fmt.Fprintf(w, "      %s\n", res.Error)
		}
		for _, f := range res.Failures {
			fmt.Fprintf(w, "      %s\n", f)
		}
		if !res.Passed && res.ExecutionID != nil {
			fmt.Fprintf(w, "      execution %s\n", res.ExecutionID)
		}
	}
	fmt.Fprintf(w, "\n%d passed, %d failed\n", len(rep.Results)-failed, failed)
	return nil
}
