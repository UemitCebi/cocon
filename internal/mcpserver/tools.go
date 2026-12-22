package mcpserver

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"cocon.xebi.io/internal/auth"
)

// tools holds what tool handlers of one request need.
type tools struct {
	cfg     Config
	p       auth.Principal
	api     apiCall
	project string
}

// Tool inputs. Optional fields carry omitempty, so the inferred schema
// does not require them.
type (
	noInput    struct{}
	workflowIn struct {
		WorkflowID string `json:"workflowId" jsonschema:"the workflow ID"`
	}
	executionsIn struct {
		WorkflowID string `json:"workflowId" jsonschema:"the workflow ID"`
		Status     string `json:"status,omitempty" jsonschema:"only executions with this status: running, waiting, succeeded, failed or cancelled"`
		Limit      int    `json:"limit,omitempty" jsonschema:"at most this many (1-100, default 20), newest first"`
	}
	approvalIn struct {
		ApprovalID string `json:"approvalId" jsonschema:"the approval ID"`
	}
	publishIn struct {
		WorkflowID string         `json:"workflowId" jsonschema:"the workflow ID"`
		Message    string         `json:"message,omitempty" jsonschema:"what changed, for the reviewer"`
		Fixtures   []evidenceItem `json:"fixtures,omitempty" jsonschema:"fixtures to run against the draft now; the person who decides sees the results"`
	}
	evidenceItem struct {
		Key     string         `json:"key,omitempty" jsonschema:"the workflow's key"`
		Name    string         `json:"name" jsonschema:"the fixture name"`
		Trace   string         `json:"trace,omitempty" jsonschema:"the trace it was made from, as propose_workflow returned it"`
		Fixture map[string]any `json:"fixture" jsonschema:"the fixture: trigger, input, pin, timeout, state, expect"`
	}
	executionIn struct {
		ExecutionID string `json:"executionId" jsonschema:"the execution ID"`
	}
	nodeOutputIn struct {
		ExecutionID string `json:"executionId" jsonschema:"the execution ID"`
		NodeID      string `json:"nodeId" jsonschema:"the node ID"`
		Scope       string `json:"scope,omitempty" jsonschema:"the run's scope inside loops; empty for top-level runs"`
	}
	nodeTypesIn struct {
		Types []string `json:"types,omitempty" jsonschema:"node types to describe in full, e.g. http.request@1; without, a summary of all types"`
	}
	workflowItem struct {
		Key        string         `json:"key" jsonschema:"the workflow key, e.g. billing/sync-invoices"`
		Definition map[string]any `json:"definition" jsonschema:"the workflow definition in source form"`
	}
	validateIn struct {
		Key        string         `json:"key" jsonschema:"the workflow key, e.g. billing/sync-invoices"`
		Definition map[string]any `json:"definition" jsonschema:"the workflow definition in source form"`
	}
	deployIn struct {
		Workflows []workflowItem `json:"workflows" jsonschema:"the workflows to save as drafts"`
		DryRun    bool           `json:"dryRun,omitempty" jsonschema:"only plan: show what would change"`
	}
	fixtureItem struct {
		Key     string         `json:"key" jsonschema:"the key of the workflow under test"`
		Name    string         `json:"name" jsonschema:"the fixture name"`
		Trace   string         `json:"trace,omitempty" jsonschema:"the trace it was made from, as propose_workflow returned it"`
		Fixture map[string]any `json:"fixture" jsonschema:"the fixture: trigger, input, pin, live, timeout, state, expect"`
	}
	testsIn struct {
		Workflows []workflowItem `json:"workflows" jsonschema:"the workflows in source form, including those the tested ones reference"`
		Fixtures  []fixtureItem  `json:"fixtures" jsonschema:"the fixtures to run"`
	}
	proposeIn struct {
		Task   string   `json:"task" jsonschema:"the task name the attempts were recorded under with call_node, e.g. refund-order"`
		Traces []string `json:"traces,omitempty" jsonschema:"IDs of succeeded traces of the task to use (at most 20); default: the latest 10"`
	}
	runWorkflowIn struct {
		Key        string `json:"key,omitempty" jsonschema:"the workflow key, e.g. billing/sync-invoices"`
		WorkflowID string `json:"workflowId,omitempty" jsonschema:"the workflow ID, for workflows without a key"`
		Input      any    `json:"input,omitempty" jsonschema:"the trigger items: a JSON object or an array of objects"`
	}
	runIn struct {
		Input any `json:"input,omitempty" jsonschema:"the trigger items: a JSON object or an array of objects"`
	}
)

var readOnly = &mcp.ToolAnnotations{ReadOnlyHint: true}

// addReadTools adds the reading tools; invoke-only tokens get the execution
// tools for their runs.
func (t tools) addReadTools(s *mcp.Server, all bool) {
	addTool(t, s, &mcp.Tool{Name: "get_execution", Annotations: readOnly,
		Description: "An execution: status, error, and every node run with its status, error and item counts per port."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in executionIn) (*mcp.CallToolResult, any, error) {
			return t.get(ctx, "/v1/executions/%s", in.ExecutionID)
		})
	addTool(t, s, &mcp.Tool{Name: "get_approval", Annotations: readOnly,
		Description: "An approval you requested: status (pending, approved, failed, rejected, expired), the decision's comment, and once approved the result of the action. Actions that an approval policy gates return an approval instead of running (ADR 0031)."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in approvalIn) (*mcp.CallToolResult, any, error) {
			return t.get(ctx, "/v1/approvals/%s", in.ApprovalID)
		})
	addTool(t, s, &mcp.Tool{Name: "get_node_output", Annotations: readOnly,
		Description: "The input references, output items per port and attempts of one node run of an execution."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in nodeOutputIn) (*mcp.CallToolResult, any, error) {
			if _, err := uuid.Parse(in.ExecutionID); err != nil {
				return nil, nil, fmt.Errorf("executionId must be a UUID")
			}
			path := "/v1/executions/" + in.ExecutionID + "/node-runs/" + url.PathEscape(in.NodeID)
			if in.Scope != "" {
				path += "?scope=" + url.QueryEscape(in.Scope)
			}
			return t.result(t.api.do(ctx, "GET", path, nil))
		})
	if !all {
		return
	}
	t.addGuide(s)
	t.addPolicies(s)
	addTool(t, s, &mcp.Tool{Name: "list_workflows", Annotations: readOnly,
		Description: "The project's workflows: ID, key, name, whether published and active."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, any, error) {
			return t.result(t.api.do(ctx, "GET", "/v1/projects/"+t.project+"/workflows", nil))
		})
	addTool(t, s, &mcp.Tool{Name: "get_workflow", Annotations: readOnly,
		Description: "A workflow with its draft definition and the draft's validation issues."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in workflowIn) (*mcp.CallToolResult, any, error) {
			return t.get(ctx, "/v1/workflows/%s", in.WorkflowID)
		})
	addTool(t, s, &mcp.Tool{Name: "get_workflow_state", Annotations: readOnly,
		Description: "A workflow's state kept across executions (watermarks, ADR 0032): read as state.<key> in expressions, changed by core.setState, saved only when an execution succeeds. Version 0: never saved. Only a person can reset it."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in workflowIn) (*mcp.CallToolResult, any, error) {
			return t.get(ctx, "/v1/workflows/%s/state", in.WorkflowID)
		})
	addTool(t, s, &mcp.Tool{Name: "list_executions", Annotations: readOnly,
		Description: "A workflow's executions, newest first."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in executionsIn) (*mcp.CallToolResult, any, error) {
			if _, err := uuid.Parse(in.WorkflowID); err != nil {
				return nil, nil, fmt.Errorf("workflowId must be a UUID")
			}
			q := url.Values{}
			if in.Status != "" {
				q.Set("status", in.Status)
			}
			q.Set("limit", fmt.Sprint(cmp.Or(in.Limit, 20)))
			return t.result(t.api.do(ctx, "GET", "/v1/workflows/"+in.WorkflowID+"/executions?"+q.Encode(), nil))
		})
	t.addNodeTypes(s)
	addTool(t, s, &mcp.Tool{Name: "record_fixture", Annotations: readOnly,
		Description: "Turns a finished execution into a test fixture: trigger items as input, nodes with side effects pinned, every other node expected to do what it did. Review the warnings, and replace personal data and secrets before storing it."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in executionIn) (*mcp.CallToolResult, any, error) {
			return t.get(ctx, "/v1/executions/%s/fixture", in.ExecutionID)
		})
}

// addGuide adds get_authoring_guide, for readers and act tokens.
func (t tools) addGuide(s *mcp.Server) {
	addTool(t, s, &mcp.Tool{Name: "get_authoring_guide", Annotations: readOnly,
		Description: "How to write cocon workflows and fixtures: the definition format with an example, expressions ({{ }}, variables, functions, number rounding), the Code node, fixtures, acting with call_node, the repository layout and the working loop. Read it before writing a workflow or fixture, or before your first call_node."},
		func(context.Context, *mcp.CallToolRequest, noInput) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: authoringGuide}}}, nil, nil
		})
}

// addPolicies adds list_approval_policies, for readers and act tokens.
func (t tools) addPolicies(s *mcp.Server) {
	addTool(t, s, &mcp.Tool{Name: "list_approval_policies", Annotations: readOnly,
		Description: "The project's approval policies: which of your actions (publish, run, deploy, act) wait for a person, for which workflows or node types, and how long a request stays open."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, any, error) {
			return t.result(t.api.do(ctx, "GET", "/v1/projects/"+t.project+"/approval-policies", nil))
		})
}

// addNodeTypes adds describe_node_types, for readers and act tokens.
func (t tools) addNodeTypes(s *mcp.Server) {
	addTool(t, s, &mcp.Tool{Name: "describe_node_types", Annotations: readOnly,
		Description: "The installed node types. Without types: type, name, category and description of each. With types: their full description, including ports, parameter schema and credential slots."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in nodeTypesIn) (*mcp.CallToolResult, any, error) {
			return t.nodeTypes(ctx, in.Types)
		})
}

// addAuthorTools adds the tools that change drafts and test them.
func (t tools) addAuthorTools(s *mcp.Server) {
	addTool(t, s, &mcp.Tool{Name: "export_workflows", Annotations: readOnly,
		Description: "The project's drafts in source form (credentials by name, workflow references as \"key:<key>\"), ready to change and deploy."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ noInput) (*mcp.CallToolResult, any, error) {
			return t.result(t.api.do(ctx, "GET", "/v1/projects/"+t.project+"/export", nil))
		})
	addTool(t, s, &mcp.Tool{Name: "validate_workflow", Annotations: readOnly,
		InputSchema: inputSchema[validateIn](map[string][]byte{"definition": definitionSchemaJSON}),
		Description: "Validates one workflow in source form against the project (credential names, key references, node parameters) without changing anything."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in validateIn) (*mcp.CallToolResult, any, error) {
			body := map[string]any{"workflows": []workflowItem{{Key: in.Key, Definition: in.Definition}}, "dryRun": true}
			raw, err := t.api.do(ctx, "POST", "/v1/projects/"+t.project+"/deploy", body)
			var ae *apiError
			if errorsAs(err, &ae) && ae.Status == 422 {
				return t.result(ae.Body, nil) // the plan with issues is the answer
			}
			return t.result(raw, err)
		})
	addTool(t, s, &mcp.Tool{Name: "deploy",
		InputSchema: inputSchema[deployIn](map[string][]byte{"workflows[].definition": definitionSchemaJSON}),
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: ptr(false)},
		Description: "Saves workflows in source form as drafts, by key, in one transaction (new keys create workflows). Never publishes: a person publishes. With dryRun it only plans."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in deployIn) (*mcp.CallToolResult, any, error) {
			raw, err := t.api.do(ctx, "POST", "/v1/projects/"+t.project+"/deploy", map[string]any{"workflows": in.Workflows, "dryRun": in.DryRun})
			var ae *apiError
			if errorsAs(err, &ae) && ae.Status == 422 {
				return t.errorResult("some workflows have validation errors; nothing was saved", ae.Body)
			}
			return t.result(raw, err)
		})
	addTool(t, s, &mcp.Tool{Name: "propose_workflow", Annotations: readOnly,
		Description: "Turns repeated work into a workflow: compares the succeeded traces of a task (at least 3 with the same steps, recorded with call_node and end_trace) and returns a linear draft with a suggested key, one fixture per trace and a report. " +
			"Values that never changed are literals, values that came from an earlier step are references, the rest is the workflow's input. " +
			"Nothing is saved. Fix what report.unexplained names, check report.notCovered, then run_tests with the fixtures, deploy and request_publish as usual."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in proposeIn) (*mcp.CallToolResult, any, error) {
			body := map[string]any{"task": in.Task}
			for _, id := range in.Traces {
				if _, err := uuid.Parse(id); err != nil {
					return nil, nil, fmt.Errorf("trace %q is not a UUID", id)
				}
			}
			if len(in.Traces) > 0 {
				body["traces"] = in.Traces
			}
			return t.result(t.api.do(ctx, "POST", "/v1/projects/"+t.project+"/proposals", body))
		})
	addTool(t, s, &mcp.Tool{Name: "request_publish",
		InputSchema: inputSchema[publishIn](map[string][]byte{"fixtures[].fixture": fixtureSchemaJSON}),
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false)},
		Description: "Asks a person to publish a workflow's current draft. Possible only when the project has a publish approval policy (see list_approval_policies); the result is an approval to follow with get_approval. Without a policy, a person publishes. " +
			"Pass fixtures as evidence, above all those of propose_workflow: cocon runs them against the draft and shows the person the results next to the traces the workflow was made from."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in publishIn) (*mcp.CallToolResult, any, error) {
			if _, err := uuid.Parse(in.WorkflowID); err != nil {
				return nil, nil, fmt.Errorf("%q is not a UUID", in.WorkflowID)
			}
			body := map[string]any{"message": in.Message}
			if len(in.Fixtures) > 0 {
				body["fixtures"] = in.Fixtures
			}
			return t.result(t.api.do(ctx, "POST", "/v1/workflows/"+in.WorkflowID+"/publish", body))
		})
	addTool(t, s, &mcp.Tool{Name: "run_tests",
		InputSchema: inputSchema[testsIn](map[string][]byte{"workflows[].definition": definitionSchemaJSON, "fixtures[].fixture": fixtureSchemaJSON}),
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false)},
		Description: "Runs test fixtures against workflows in source form without deploying them. Nodes that reach other systems must be pinned in the fixture. Returns pass or fail per fixture with the failed assertions and the execution ID."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in testsIn) (*mcp.CallToolResult, any, error) {
			raw, err := t.api.do(ctx, "POST", "/v1/projects/"+t.project+"/tests", map[string]any{"workflows": in.Workflows, "fixtures": in.Fixtures})
			var ae *apiError
			if errorsAs(err, &ae) && ae.Status == 422 {
				return t.errorResult("some workflows have validation errors; no fixture was run", ae.Body)
			}
			return t.result(raw, err)
		})
}

// workflowSummary is a workflow as the list endpoint returns it.
type workflowSummary struct {
	ID                 string  `json:"id"`
	Key                *string `json:"key"`
	Name               string  `json:"name"`
	PublishedVersionID *string `json:"publishedVersionId"`
	Task               string  `json:"task"`
	// Regression is set while the workflow is flagged as regressed (ADR
	// 0045 step 4).
	Regression *struct {
		Failures int `json:"failures"`
	} `json:"regression"`
}

// invocable lists the published workflows the token may invoke.
func (t tools) invocable(ctx context.Context) ([]workflowSummary, error) {
	var list struct {
		Items []workflowSummary `json:"items"`
	}
	if err := t.api.into(ctx, "GET", "/v1/projects/"+t.project+"/workflows", nil, &list); err != nil {
		return nil, err
	}
	var out []workflowSummary
	for _, w := range list.Items {
		if id, err := uuid.Parse(w.ID); err == nil && w.PublishedVersionID != nil && t.p.MayInvoke(id) {
			out = append(out, w)
		}
	}
	return out, nil
}

// addRunWorkflow adds run_workflow, which finds the workflow when it is
// called: workflows published after the agent connected run without
// reconnecting.
func (t tools) addRunWorkflow(s *mcp.Server) {
	addTool(t, s, &mcp.Tool{Name: "run_workflow",
		Annotations: &mcp.ToolAnnotations{OpenWorldHint: ptr(true)},
		Description: fmt.Sprintf("Runs a published workflow by key (or workflowId) and returns its status and the output of its last nodes. "+
			"Same as its run_<key> tool, but also for workflows published since you connected. Runs longer than %s return the execution ID; follow up with get_execution.", t.cfg.RunWait)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in runWorkflowIn) (*mcp.CallToolResult, any, error) {
			if (in.Key == "") == (in.WorkflowID == "") {
				return nil, nil, errors.New("give either key or workflowId")
			}
			ws, err := t.invocable(ctx)
			if err != nil {
				return nil, nil, err
			}
			var names []string
			for _, w := range ws {
				if (w.Key != nil && *w.Key == in.Key) || w.ID == in.WorkflowID {
					return t.run(ctx, w.ID, in.Input)
				}
				names = append(names, workflowLabel(w))
			}
			return nil, nil, fmt.Errorf("no published workflow %q that this token may run; published and allowed: %s",
				cmp.Or(in.Key, in.WorkflowID), cmp.Or(strings.Join(names, ", "), "none"))
		})
}

// addRunTools adds one run_<key> tool per published workflow the token
// may invoke.
func (t tools) addRunTools(ctx context.Context, s *mcp.Server) error {
	ws, err := t.invocable(ctx)
	if err != nil {
		return err
	}
	for _, w := range ws {
		name, label, flag := ToolName(w), workflowLabel(w), ""
		if w.Regression != nil {
			flag = t.fallback(w) + " "
		}
		addTool(t, s, &mcp.Tool{Name: name, Title: w.Name,
			Annotations: &mcp.ToolAnnotations{OpenWorldHint: ptr(true)},
			Description: flag + fmt.Sprintf("Runs the published workflow %q (%s) and returns its status and the output of its last nodes. "+
				"Runs longer than %s return the execution ID; follow up with get_execution.", w.Name, label, t.cfg.RunWait)},
			func(ctx context.Context, _ *mcp.CallToolRequest, in runIn) (*mcp.CallToolResult, any, error) {
				return t.run(ctx, w.ID, in.Input)
			})
	}
	return nil
}

// workflowLabel is a workflow's key, or its ID without one.
func workflowLabel(w workflowSummary) string {
	if w.Key != nil {
		return *w.Key
	}
	return w.ID
}

// ToolName is the run tool of a workflow: run_<key> with "/" as "_" (keys
// have no "_", so names stay unique), or run_<id> without a key.
func ToolName(w workflowSummary) string {
	if w.Key != nil && len(*w.Key) <= 120 {
		return "run_" + strings.ReplaceAll(*w.Key, "/", "_")
	}
	return "run_" + strings.ReplaceAll(w.ID, "-", "")
}

// maxOutputItems bounds the items per port a run tool returns.
const maxOutputItems = 100

type runResult struct {
	ExecutionID string                                 `json:"executionId"`
	TraceID     string                                 `json:"traceId,omitempty"`
	Status      string                                 `json:"status"`
	Error       json.RawMessage                        `json:"error,omitempty"`
	Outputs     map[string]map[string][]map[string]any `json:"outputs,omitempty"`
	Truncated   bool                                   `json:"truncated,omitempty"`
	Message     string                                 `json:"message,omitempty"`
	Hint        string                                 `json:"hint,omitempty"`
}

// run starts the published version, waits up to RunWait and returns the
// outputs of the last nodes (nodes without outgoing connections).
func (t tools) run(ctx context.Context, workflowID string, input any) (*mcp.CallToolResult, any, error) {
	body := map[string]any{}
	if input != nil {
		body["input"] = input
	}
	var started struct {
		ExecutionID string          `json:"executionId"`
		VersionID   string          `json:"versionId"`
		Approval    json.RawMessage `json:"approval"`
	}
	raw, err := t.api.do(ctx, "POST", "/v1/workflows/"+workflowID+"/executions", body)
	if err == nil {
		err = json.Unmarshal(raw, &started)
	}
	if err != nil {
		return nil, nil, err
	}
	if len(started.Approval) > 0 { // an approval policy gates the run (ADR 0031)
		return t.result(raw, nil)
	}
	res, err := t.await(ctx, runResult{ExecutionID: started.ExecutionID}, func(ctx context.Context) (map[string]bool, error) {
		var version struct {
			Definition struct {
				Nodes []struct {
					ID string `json:"id"`
				} `json:"nodes"`
				Connections []struct {
					From string `json:"from"`
				} `json:"connections"`
			} `json:"definition"`
		}
		if err := t.api.into(ctx, "GET", "/v1/workflows/"+workflowID+"/versions/"+url.PathEscape(started.VersionID), nil, &version); err != nil {
			return nil, err
		}
		// Last nodes: nodes of the version without outgoing connections.
		last := map[string]bool{}
		for _, n := range version.Definition.Nodes {
			last[n.ID] = true
		}
		for _, c := range version.Definition.Connections {
			delete(last, c.From)
		}
		return last, nil
	})
	if err != nil {
		return nil, nil, err
	}
	// This run may have set the flag, or an earlier one.
	var w workflowSummary
	if err := t.api.into(ctx, "GET", "/v1/workflows/"+workflowID, nil, &w); err == nil && w.Regression != nil {
		res.Hint = t.fallback(w)
	}
	return t.json(res)
}

// fallback tells the agent what to do while a workflow is flagged as
// regressed: do the task step by step, and report it.
func (t tools) fallback(w workflowSummary) string {
	msg := fmt.Sprintf("REGRESSED: the workflow %q is failing and flagged. Report the failure to your user; a person decides what happens to it.", workflowLabel(w))
	if t.p.Scope.Has(auth.CapAct) {
		return msg + fmt.Sprintf(" Until a new version is published, do the work step by step with call_node and the task %s, after checking what the failed run already did; those traces are the evidence for a fixed version.", w.Task)
	}
	return msg + " This token cannot do the work step by step; that needs the act capability."
}

// await waits up to RunWait for an execution and returns the outputs of
// the top-level nodes that nodes picks once it has finished.
func (t tools) await(ctx context.Context, res runResult, nodes func(context.Context) (map[string]bool, error)) (runResult, error) {
	waitCtx, cancel := context.WithTimeout(ctx, t.cfg.RunWait)
	defer cancel()
	var ex struct {
		Status   string          `json:"status"`
		Error    json.RawMessage `json:"error"`
		NodeRuns []struct {
			NodeID string `json:"nodeId"`
			Scope  string `json:"scope"`
			Status string `json:"status"`
		} `json:"nodeRuns"`
	}
	tick := time.NewTicker(t.cfg.Poll)
	defer tick.Stop()
	for {
		if err := t.api.into(ctx, "GET", "/v1/executions/"+res.ExecutionID, nil, &ex); err != nil {
			return res, err
		}
		if ex.Status != "running" {
			break
		}
		select {
		case <-waitCtx.Done():
			res.Status, res.Message = "running", "still running; follow up with get_execution"
			return res, nil
		case <-tick.C:
		}
	}
	res.Status, res.Error = ex.Status, ex.Error
	if ex.Status == "waiting" {
		res.Message = "waiting durably (a wait or an approval); follow up with get_execution"
		return res, nil
	}
	pick, err := nodes(ctx)
	if err != nil {
		return res, err
	}
	for _, run := range ex.NodeRuns {
		if run.Scope != "" || run.Status != "succeeded" || !pick[run.NodeID] {
			continue
		}
		var nr struct {
			Outputs map[string][]map[string]any `json:"outputs"`
		}
		if err := t.api.into(ctx, "GET", "/v1/executions/"+res.ExecutionID+"/node-runs/"+url.PathEscape(run.NodeID), nil, &nr); err != nil {
			return res, err
		}
		for port, items := range nr.Outputs {
			if len(items) > maxOutputItems {
				nr.Outputs[port], res.Truncated = items[:maxOutputItems], true
			}
		}
		if res.Outputs == nil {
			res.Outputs = map[string]map[string][]map[string]any{}
		}
		res.Outputs[run.NodeID] = nr.Outputs
	}
	if res.Truncated {
		res.Message = fmt.Sprintf("outputs cut to %d items per port; get_node_output has all", maxOutputItems)
	}
	return res, nil
}

// nodeTypes summarizes the node types, or describes the named ones fully.
func (t tools) nodeTypes(ctx context.Context, types []string) (*mcp.CallToolResult, any, error) {
	var all struct {
		Items []map[string]any `json:"items"`
	}
	if err := t.api.into(ctx, "GET", "/v1/node-types", nil, &all); err != nil {
		return nil, nil, err
	}
	ref := func(d map[string]any) string { return fmt.Sprintf("%v@%v", d["type"], d["version"]) }
	if len(types) == 0 {
		out := make([]map[string]any, len(all.Items))
		for i, d := range all.Items {
			out[i] = map[string]any{"type": ref(d), "displayName": d["displayName"], "category": d["category"], "description": d["description"]}
		}
		return t.json(map[string]any{"items": out})
	}
	var out []map[string]any
	for _, d := range all.Items {
		if slices.Contains(types, ref(d)) {
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		return nil, nil, fmt.Errorf("no node type matches %s; call describe_node_types without types for the list", strings.Join(types, ", "))
	}
	return t.json(map[string]any{"items": out})
}

// get calls GET pathf with one UUID argument, checked first so that tool
// input never reaches the path unescaped.
func (t tools) get(ctx context.Context, pathf, id string) (*mcp.CallToolResult, any, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, nil, fmt.Errorf("%q is not a UUID", id)
	}
	return t.result(t.api.do(ctx, "GET", fmt.Sprintf(pathf, id), nil))
}

// result turns an API answer into a tool result; API errors become tool
// errors with the API's message, so the agent can correct itself.
func (t tools) result(raw json.RawMessage, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: indent(raw)}}}, nil, nil
}

func (t tools) errorResult(msg string, body json.RawMessage) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg + "\n" + indent(body)}}}, nil, nil
}

func (t tools) json(v any) (*mcp.CallToolResult, any, error) {
	b, err := json.Marshal(v)
	return t.result(b, err)
}

func indent(raw []byte) string {
	var buf bytes.Buffer
	if json.Indent(&buf, raw, "", "  ") != nil {
		return string(raw)
	}
	return buf.String()
}

func ptr[T any](v T) *T { return &v }
