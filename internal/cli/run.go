package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"cocon.xebi.io/internal/deploy"
	"cocon.xebi.io/internal/engine/graph"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/workflow"
)

// runNamespace derives stable workflow IDs for `cocon run` from tenant,
// project and workflow name, so repeated runs of a file share one workflow
// and its version history.
var runNamespace = uuid.MustParse("6f0c4f43-5d1e-4c55-9d43-1f4f3f5c0c01")

// cancelGrace bounds how long `cocon run` waits for a cancelled execution to
// settle before it gives up and exits.
const cancelGrace = 30 * time.Second

const runLease = 3 * time.Second

type runOptions struct {
	file    string // workflow JSON path, "-" for stdin
	input   string // JSON, @file or "-" (stdin)
	trigger string
	tenant  string
	project string
	timeout time.Duration
	format  string // json | text
	items   bool   // include output items (json format)
}

func newRunCmd() *cobra.Command {
	var o runOptions
	cmd := &cobra.Command{
		Use:   "run <workflow.json | ->",
		Short: "Run a workflow file locally against the configured database and print the result",
		Long: `Run stores the workflow as a draft snapshot in a local tenant and project
(created on first use), starts it with the given input and executes it with an
in-process worker that only claims that tenant's node runs. It prints the
execution with every node run and, in JSON format, their output items.

The exit status is 0 when the execution succeeded and 1 otherwise. Ctrl-C
cancels the execution.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.file = args[0]
			if o.format != "json" && o.format != "text" {
				return fmt.Errorf("invalid --format %q (want json or text)", o.format)
			}
			cfg, err := loadConfig()
			if err != nil {
				return err
			}
			log := newLogger(cfg)
			st, err := store.Open(cmd.Context(), cfg.DatabaseURL, store.WithMaxConns(int32(cfg.WorkerConcurrency+4))) //nolint:gosec // bounded by config validation
			if err != nil {
				return err
			}
			defer st.Close()
			if err := st.CheckSchema(cmd.Context()); err != nil {
				return err
			}
			if err := setupBlobs(cmd.Context(), cfg, st, log); err != nil {
				return err
			}
			engine, reg, _ := newEngine(cfg, st, log)
			return runWorkflow(cmd.Context(), o, runEnv{store: st, engine: engine, registry: reg, log: log,
				concurrency: cfg.WorkerConcurrency, stdin: cmd.InOrStdin(), stdout: cmd.OutOrStdout()})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&o.input, "input", "i", "", `trigger input: JSON, @file or "-" for stdin (default: one empty item)`)
	f.StringVar(&o.trigger, "trigger", "", "trigger node ID (default: the only manual trigger)")
	f.StringVar(&o.tenant, "tenant", "local", "tenant slug (created if missing)")
	f.StringVar(&o.project, "project", "local", "project name (created if missing)")
	f.DurationVar(&o.timeout, "timeout", 10*time.Minute, "cancel the execution after this long (0: no limit)")
	f.StringVarP(&o.format, "format", "o", "json", "output format: json | text")
	f.BoolVar(&o.items, "items", true, "include output items in JSON output")
	return cmd
}

type runEnv struct {
	store       *store.Store
	engine      *runner.Engine
	registry    *registry.Registry
	log         *slog.Logger
	concurrency int
	stdin       io.Reader
	stdout      io.Writer
}

// RunResult is the JSON printed by `cocon run`.
type RunResult struct {
	ExecutionID string          `json:"executionId"`
	WorkflowID  string          `json:"workflowId"`
	VersionID   string          `json:"versionId"`
	Status      string          `json:"status"`
	Error       json.RawMessage `json:"error,omitempty"`
	Nodes       []RunNode       `json:"nodes"`
}

// RunNode is one node run with its outputs per port.
type RunNode struct {
	store.NodeRunSummary
	Outputs map[string][]map[string]any `json:"outputs,omitempty"`
}

func runWorkflow(ctx context.Context, o runOptions, env runEnv) error {
	raw, err := readSource(o.file, env.stdin)
	if err != nil {
		return fmt.Errorf("read workflow: %w", err)
	}
	// Check first with stand-in IDs for portable references (credentials by
	// name, key: references), so nothing is stored for an invalid file.
	check, err := workflow.Parse(raw)
	if err != nil {
		return err
	}
	if issues := placeholders(check, nil); issues.HasErrors() {
		return issues.Err()
	}
	if _, err := graph.Compile(check, env.registry); err != nil {
		return err
	}
	def, err := workflow.Parse(raw)
	if err != nil {
		return err
	}
	var input json.RawMessage
	if o.input != "" {
		src := o.input
		if strings.HasPrefix(src, "@") {
			src = src[1:]
		} else if src != "-" {
			input = json.RawMessage(src)
		}
		if input == nil {
			if input, err = readSource(src, env.stdin); err != nil {
				return fmt.Errorf("read input: %w", err)
			}
		}
	}

	tenant, err := env.store.EnsureTenant(ctx, o.tenant, o.tenant)
	if err != nil {
		return err
	}
	project, err := env.store.EnsureProject(ctx, tenant, o.project)
	if err != nil {
		return err
	}
	if err := resolveLocal(ctx, env.store, tenant, project, def); err != nil {
		return err
	}
	wfID := uuid.NewSHA1(runNamespace, []byte(tenant.String()+"/"+project.String()+"/"+def.Name))
	if err := env.store.EnsureWorkflow(ctx, tenant, project, wfID, def.Name); err != nil {
		return err
	}
	version, err := env.store.SaveVersion(ctx, tenant, wfID, def, store.VersionDraftSnapshot, "", "cocon run")
	if err != nil {
		return err
	}

	// The worker stops when the execution has settled; it only claims this
	// tenant's runs so a shared database's other work is left alone.
	workerCtx, stopWorker := context.WithCancel(context.WithoutCancel(ctx))
	workerDone := make(chan error, 1)
	w := runner.NewWorker(env.engine, runner.WorkerConfig{
		ID: fmt.Sprintf("cocon-run-%d", os.Getpid()), Concurrency: env.concurrency, TenantID: tenant,
		// Heartbeats every Lease/3 also notice cancellation: a short lease
		// makes Ctrl-C take effect within a second.
		Lease: runLease,
	}, env.log)
	go func() { workerDone <- w.Run(workerCtx) }()
	defer func() {
		stopWorker()
		if err := <-workerDone; err != nil && !errors.Is(err, context.Canceled) {
			env.log.Error("worker stopped with error", "err", err)
		}
	}()

	execID, err := env.engine.Start(ctx, runner.StartRequest{TenantID: tenant, WorkflowID: wfID, VersionID: version,
		TriggerNodeID: o.trigger, Input: input})
	if err != nil {
		return err
	}
	env.log.Info("execution started", "execution", execID, "workflow", wfID, "version", version)

	waitCtx := ctx
	if o.timeout > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, o.timeout)
		defer cancel()
	}
	status, err := waitExecution(waitCtx, env.store, tenant, execID)
	if err != nil {
		if waitCtx.Err() == nil {
			return err
		}
		// Interrupted or timed out: cancel and let the run settle.
		env.log.Warn("cancelling execution", "execution", execID, "reason", context.Cause(waitCtx))
		settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelGrace)
		defer cancel()
		if err := env.engine.Cancel(settle, tenant, execID); err != nil {
			return fmt.Errorf("cancel execution %s: %w", execID, err)
		}
		if status, err = waitExecution(settle, env.store, tenant, execID); err != nil {
			return fmt.Errorf("execution %s did not settle after cancel: %w", execID, err)
		}
	}

	res, err := collectResult(context.WithoutCancel(ctx), env.store, tenant, execID, o.items)
	if err != nil {
		return err
	}
	res.WorkflowID, res.VersionID = wfID.String(), version
	if err := printResult(env.stdout, o.format, res); err != nil {
		return err
	}
	if status != "succeeded" {
		return fmt.Errorf("execution %s %s", execID, status)
	}
	return nil
}

func readSource(path string, stdin io.Reader) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(stdin)
	}
	return os.ReadFile(path) //nolint:gosec // the user names the file to run
}

// waitExecution polls until the execution has finished or waits durably
// (cocon run has no scheduler to wake it) and returns its status.
func waitExecution(ctx context.Context, st *store.Store, tenant, id uuid.UUID) (string, error) {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		ex, err := st.Execution(ctx, tenant, id)
		if err != nil {
			return "", err
		}
		if ex.Status != "running" {
			return ex.Status, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-t.C:
		}
	}
}

func collectResult(ctx context.Context, st *store.Store, tenant, id uuid.UUID, withItems bool) (RunResult, error) {
	ex, err := st.Execution(ctx, tenant, id)
	if err != nil {
		return RunResult{}, err
	}
	runs, err := st.NodeRuns(ctx, tenant, id)
	if err != nil {
		return RunResult{}, err
	}
	res := RunResult{ExecutionID: id.String(), Status: ex.Status, Error: ex.Error, Nodes: make([]RunNode, len(runs))}
	for i, r := range runs {
		n := RunNode{NodeRunSummary: r}
		if withItems {
			for port, count := range r.ItemCounts {
				if count == 0 {
					continue
				}
				items, err := loadItems(ctx, st, tenant, id, r, port)
				if err != nil {
					return RunResult{}, err
				}
				if n.Outputs == nil {
					n.Outputs = map[string][]map[string]any{}
				}
				n.Outputs[port] = items
			}
		}
		res.Nodes[i] = n
	}
	return res, nil
}

// loadItems returns the JSON of the items a run emitted on port (lineage is
// left out), with numbers kept exact.
func loadItems(ctx context.Context, st *store.Store, tenant, id uuid.UUID, r store.NodeRunSummary, port string) ([]map[string]any, error) {
	raw, err := st.LoadOutputItems(ctx, tenant, id, store.InputRef{FromNode: r.NodeID, FromScope: r.Scope, FromPort: port})
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var items []struct {
		JSON map[string]any `json:"json"`
	}
	if err := dec.Decode(&items); err != nil {
		return nil, fmt.Errorf("decode output of %s.%s: %w", r.NodeID, port, err)
	}
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i] = it.JSON
	}
	return out, nil
}

func printResult(w io.Writer, format string, res RunResult) error {
	if format == "json" {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	fmt.Fprintf(w, "execution %s %s (workflow %s, version %.12s)\n", res.ExecutionID, res.Status, res.WorkflowID, res.VersionID)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, n := range res.Nodes {
		node := n.NodeID
		if n.Scope != "" {
			node += "@" + n.Scope
		}
		detail := portCounts(n.ItemCounts)
		if len(n.Error) > 0 {
			detail = errorMessage(n.Error)
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", node, n.Status, detail)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(res.Error) > 0 {
		fmt.Fprintf(w, "error: %s\n", errorMessage(res.Error))
	}
	return nil
}

func portCounts(counts map[string]int) string {
	var parts []string
	for _, p := range slices.Sorted(maps.Keys(counts)) {
		parts = append(parts, fmt.Sprintf("%s=%d", p, counts[p]))
	}
	return strings.Join(parts, " ")
}

func errorMessage(raw json.RawMessage) string {
	var e struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &e); err != nil || e.Message == "" {
		return string(raw)
	}
	return e.Message
}

// resolveLocal resolves portable references (ADR 0027) against the local
// project: credentials by name, workflows by key.
func resolveLocal(ctx context.Context, st *store.Store, tenant, project uuid.UUID, def *workflow.Definition) error {
	cur, creds, err := st.DeployState(ctx, tenant, project)
	if err != nil {
		return err
	}
	refs := deploy.Refs{Credentials: creds, Workflows: map[string]string{}}
	for _, c := range cur {
		if c.Key != "" {
			refs.Workflows[c.Key] = c.ID.String()
		}
	}
	if issues := deploy.Resolve(def, refs); issues.HasErrors() {
		return issues.Err()
	}
	return nil
}
