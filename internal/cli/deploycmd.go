package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"cocon.xebi.io/internal/config"
	"cocon.xebi.io/internal/deploy"
	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/testrun"
	"cocon.xebi.io/internal/workflow"
)

// ExitError carries a process exit code other than 1 (plan
// --detailed-exitcode: 2 means changes are pending).
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

// repoFlags are shared by the repository commands.
type repoFlags struct {
	url, project, output string
}

func (f *repoFlags) add(cmd *cobra.Command, remote bool) {
	if remote {
		cmd.Flags().StringVar(&f.url, "url", "", "server URL (default $COCON_URL)")
		cmd.Flags().StringVar(&f.project, "project", "", "project name or ID (default: cocon.json)")
	}
	cmd.Flags().StringVarP(&f.output, "output", "o", "text", "output format: text or json")
}

func dirArg(args []string) string {
	if len(args) == 1 {
		return args[0]
	}
	return "."
}

func newValidateCmd() *cobra.Command {
	var f repoFlags
	cmd := &cobra.Command{
		Use:   "validate [dir]",
		Short: "Validate a workflow repository offline (workflows/<key>.json, cocon.json)",
		Long: `Validate parses every workflow file, checks keys and key: references within
the repository, and compiles each workflow with the built-in node types. It
needs no server: credential names are checked on deploy.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return validateRepo(cmd.OutOrStdout(), dirArg(args), f.output)
		},
	}
	f.add(cmd, false)
	return cmd
}

// fileResult is the validation outcome of one file.
type fileResult struct {
	Key    string          `json:"key"`
	Issues workflow.Issues `json:"issues,omitempty"`
}

func validateRepo(w io.Writer, dir, output string) error {
	r, err := loadRepo(dir)
	if err != nil {
		return err
	}
	reg := newRegistry(config.Config{})
	keys := make([]string, len(r.items))
	for i, it := range r.items {
		keys[i] = it.Key
	}
	var results []fileResult
	failed := false
	defs := map[string]*workflow.Definition{}
	for _, it := range r.items {
		res := fileResult{Key: it.Key}
		def, err := workflow.Parse(it.Definition)
		if err != nil {
			res.Issues = workflow.Issues{{Severity: workflow.SeverityError, Code: workflow.CodeInvalidFormat, Message: err.Error()}}
		} else if res.Issues = append(placeholders(def, keys), testrun.RejectPinned(def)...); !res.Issues.HasErrors() {
			if _, err := graph.Compile(def, reg); err != nil {
				var ve *workflow.ValidationError
				if errors.As(err, &ve) {
					res.Issues = append(res.Issues, ve.Issues...)
				} else {
					res.Issues = append(res.Issues, workflow.Issue{Severity: workflow.SeverityError, Code: workflow.CodeInvalidValue, Message: err.Error()})
				}
			}
		}
		failed = failed || res.Issues.HasErrors()
		if !res.Issues.HasErrors() {
			defs[it.Key] = def
		}
		results = append(results, res)
	}
	fixtures := checkFixtures(r, defs, reg)
	for _, fx := range fixtures {
		failed = failed || fx.Error != ""
	}
	if output == "json" {
		if err := writeIndented(w, map[string]any{"valid": !failed, "workflows": results, "fixtures": fixtures}); err != nil {
			return err
		}
	} else {
		for _, res := range results {
			status := "ok"
			if res.Issues.HasErrors() {
				status = "invalid"
			}
			fmt.Fprintf(w, "%-8s %s\n", status, res.Key)
			printIssues(w, res.Issues)
		}
		for _, fx := range fixtures {
			status := "ok"
			if fx.Error != "" {
				status = "invalid"
			}
			fmt.Fprintf(w, "%-8s %s (test %s)\n", status, fx.Key, fx.Name)
			if fx.Error != "" {
				fmt.Fprintf(w, "         %s\n", fx.Error)
			}
		}
	}
	if failed {
		return errors.New("validation failed")
	}
	return nil
}

func printIssues(w io.Writer, issues workflow.Issues) {
	for _, is := range issues {
		path := is.Path
		if path == "" {
			path = "-"
		}
		fmt.Fprintf(w, "         %s %s: %s\n", is.Severity, path, is.Message)
	}
}

type deployFlags struct {
	repoFlags
	publish  bool
	message  string
	detailed bool
}

func newPlanCmd() *cobra.Command {
	var f deployFlags
	cmd := &cobra.Command{
		Use:   "plan [dir]",
		Short: "Show what deploy would change on the server (dry run)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return deployRepo(cmd.Context(), cmd.OutOrStdout(), dirArg(args), f, true)
		},
	}
	f.add(cmd, true)
	cmd.Flags().BoolVar(&f.publish, "publish", false, "plan publishing too")
	cmd.Flags().BoolVar(&f.detailed, "detailed-exitcode", false, "exit 2 when changes are pending, 0 when none")
	return cmd
}

func newDeployCmd() *cobra.Command {
	var f deployFlags
	cmd := &cobra.Command{
		Use:   "deploy [dir]",
		Short: "Deploy a workflow repository to the server atomically",
		Long: `Deploy sends every workflow file of the repository to the server, which
resolves credential names and key: references, validates, and applies all
changes in one transaction: new workflows, drafts, and with --publish
published versions and the activation set in cocon.json. Workflows of the
project that have no file are reported, never deleted.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return deployRepo(cmd.Context(), cmd.OutOrStdout(), dirArg(args), f, false)
		},
	}
	f.add(cmd, true)
	cmd.Flags().BoolVar(&f.publish, "publish", false, "publish every changed workflow")
	cmd.Flags().StringVarP(&f.message, "message", "m", "", "publish message")
	return cmd
}

func deployRepo(ctx context.Context, w io.Writer, dir string, f deployFlags, dryRun bool) error {
	r, err := loadRepo(dir)
	if err != nil {
		return err
	}
	c, err := newAPIClient(f.url)
	if err != nil {
		return err
	}
	pid, err := c.projectID(ctx, cmpOr(f.project, r.manifest.Project))
	if err != nil {
		return err
	}
	req := deploy.Request{Workflows: r.items, Publish: f.publish, Message: f.message, DryRun: dryRun}
	if act := r.activation(); len(act) > 0 {
		if !f.publish {
			return errors.New("cocon.json sets activation: deploy with --publish (activation applies to published versions)")
		}
		req.Activation = act
	}
	var answer struct {
		deploy.Plan
		// An approval policy gates deploys of agent tokens (ADR 0031).
		Approval *struct {
			ID        string `json:"id"`
			ExpiresAt string `json:"expiresAt"`
		} `json:"approval"`
	}
	err = c.do(ctx, "POST", "/v1/projects/"+pid+"/deploy", req, &answer)
	plan := answer.Plan
	var ae *apiError
	if errors.As(err, &ae) && ae.Status == 422 {
		var body struct {
			Plan deploy.Plan `json:"plan"`
		}
		if json.Unmarshal(ae.Body, &body) == nil {
			if err := printPlan(w, f.output, &body.Plan); err != nil {
				return err
			}
		}
		return errors.New("some workflows are invalid; nothing was deployed")
	}
	if err != nil {
		return err
	}
	if answer.Approval != nil {
		fmt.Fprintf(w, "waiting for approval %s (expires %s): a project admin approves it at /v1/approvals/%s; nothing was deployed yet\n",
			answer.Approval.ID, answer.Approval.ExpiresAt, answer.Approval.ID)
		return &ExitError{Code: 3}
	}
	if err := printPlan(w, f.output, &plan); err != nil {
		return err
	}
	if dryRun && f.detailed && plan.Changes() {
		return &ExitError{Code: 2}
	}
	return nil
}

func printPlan(w io.Writer, output string, plan *deploy.Plan) error {
	if output == "json" {
		return writeIndented(w, plan)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "KEY\tDRAFT\tPUBLISH\tACTIVATION")
	for _, e := range plan.Entries {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", e.Key, e.Draft, dash(e.Publish), dash(e.Activation))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, e := range plan.Entries {
		if len(e.Issues) > 0 {
			fmt.Fprintf(w, "\n%s:\n", e.Key)
			printIssues(w, e.Issues)
		}
	}
	if len(plan.Unmanaged) > 0 {
		fmt.Fprintf(w, "\nNot in this repository (left as they are): %s\n", strings.Join(plan.Unmanaged, ", "))
	}
	switch {
	case !plan.Valid:
	case plan.Applied:
		fmt.Fprintln(w, "\nDeployed.")
	case !plan.Changes():
		fmt.Fprintln(w, "\nNo changes.")
	default:
		fmt.Fprintln(w, "\nPlan only; nothing was changed.")
	}
	return nil
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func newPullCmd() *cobra.Command {
	var f repoFlags
	var setKeys bool
	cmd := &cobra.Command{
		Use:   "pull [dir]",
		Short: "Write the project's workflows to files (workflows/<key>.json)",
		Long: `Pull exports the project's drafts in source form (credentials by name,
workflow references by key) into workflows/<key>.json and writes cocon.json
with the project and the active workflows. Workflows without a key get one
derived from their name (--set-keys, default on); existing files of the same
key are overwritten, other files are left alone.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return pullRepo(cmd.Context(), cmd.OutOrStdout(), dirArg(args), f, setKeys)
		},
	}
	f.add(cmd, true)
	cmd.Flags().BoolVar(&setKeys, "set-keys", true, "assign keys to workflows without one (on the server)")
	return cmd
}

type exported struct {
	WorkflowID   string          `json:"workflowId"`
	Key          *string         `json:"key"`
	SuggestedKey string          `json:"suggestedKey"`
	Definition   json.RawMessage `json:"definition"`
}

func pullRepo(ctx context.Context, w io.Writer, dir string, f repoFlags, setKeys bool) error {
	var m Manifest
	if raw, err := os.ReadFile(filepath.Join(dir, manifestFile)); err == nil {
		if err := json.Unmarshal(raw, &m); err != nil {
			return fmt.Errorf("%s: %w", manifestFile, err)
		}
	}
	m.Project = cmpOr(f.project, m.Project)
	c, err := newAPIClient(f.url)
	if err != nil {
		return err
	}
	pid, err := c.projectID(ctx, m.Project)
	if err != nil {
		return err
	}
	export := func() ([]exported, error) {
		var out struct {
			Items []exported `json:"items"`
		}
		err := c.do(ctx, "GET", "/v1/projects/"+pid+"/export", nil, &out)
		return out.Items, err
	}
	items, err := export()
	if err != nil {
		return err
	}
	if setKeys && slices.ContainsFunc(items, func(e exported) bool { return e.Key == nil }) {
		for _, e := range items {
			if e.Key == nil {
				if err := c.do(ctx, "PUT", "/v1/workflows/"+e.WorkflowID+"/key", map[string]string{"key": e.SuggestedKey}, nil); err != nil {
					return fmt.Errorf("set key of %s: %w", e.WorkflowID, err)
				}
			}
		}
		if items, err = export(); err != nil { // references now use the new keys
			return err
		}
	}
	var list struct {
		Items []struct {
			ID     string `json:"id"`
			Active bool   `json:"active"`
		} `json:"items"`
	}
	if err := c.do(ctx, "GET", "/v1/projects/"+pid+"/workflows", nil, &list); err != nil {
		return err
	}
	active := map[string]bool{}
	for _, wf := range list.Items {
		active[wf.ID] = wf.Active
	}
	m.Workflows = map[string]ManifestWorkflow{}
	written, skipped := 0, 0
	for _, e := range items {
		if e.Key == nil {
			skipped++
			continue
		}
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, e.Definition, "", "  "); err != nil {
			return err
		}
		pretty.WriteByte('\n')
		path := filepath.Join(dir, workflowsDir, filepath.FromSlash(*e.Key)+".json")
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return err
		}
		if err := os.WriteFile(path, pretty.Bytes(), 0o600); err != nil {
			return err
		}
		written++
		if active[e.WorkflowID] {
			yes := true
			m.Workflows[*e.Key] = ManifestWorkflow{Active: &yes}
		}
	}
	var mb bytes.Buffer
	if err := writeIndented(&mb, m); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, manifestFile), mb.Bytes(), 0o600); err != nil {
		return err
	}
	fmt.Fprintf(w, "Wrote %d workflow(s) and %s.\n", written, manifestFile)
	if skipped > 0 {
		fmt.Fprintf(w, "Skipped %d workflow(s) without a key (use --set-keys).\n", skipped)
	}
	return nil
}

func writeIndented(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
