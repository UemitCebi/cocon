package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"cocon.xebi.io/internal/auth"
)

// Tool inputs of the act capability (ADR 0045).
type (
	callNodeIn struct {
		Type        string            `json:"type" jsonschema:"the node type, e.g. http.request@1 (describe_node_types lists them)"`
		Params      map[string]any    `json:"params,omitempty" jsonschema:"the node's parameters, as in a workflow definition"`
		Credentials map[string]string `json:"credentials,omitempty" jsonschema:"credential slot to credential name, e.g. {\"auth\": \"billing-api\"}"`
		Input       any               `json:"input,omitempty" jsonschema:"the node's input items: a JSON object or an array of objects"`
		Task        string            `json:"task" jsonschema:"a short, stable name for what you are doing, e.g. refund-order; the same name every time you do this kind of work"`
		TraceID     string            `json:"traceId,omitempty" jsonschema:"the traceId of your first call of this attempt; leave it out on the first call"`
	}
	endTraceIn struct {
		TraceID string `json:"traceId" jsonschema:"the trace to close"`
		Outcome string `json:"outcome" jsonschema:"succeeded or failed: whether the task was done"`
		Note    string `json:"note,omitempty" jsonschema:"what happened, briefly"`
	}
	traceIn struct {
		TraceID string `json:"traceId" jsonschema:"the trace ID"`
	}
)

// addActTools adds the tools of the act capability: run one node with
// project credentials, and close a trace.
func (t tools) addActTools(s *mcp.Server) {
	scope := t.p.Scope
	types, creds := strings.Join(scope.ActTypes, ", "), strings.Join(scope.ActCredentials, ", ")
	if types == "" {
		types = "none"
	}
	if creds == "" {
		creds = "none"
	}
	addTool(t, s, &mcp.Tool{Name: "call_node",
		Annotations: &mcp.ToolAnnotations{OpenWorldHint: ptr(true)},
		Description: fmt.Sprintf("Runs one node with the project's credentials (by name; you never see them) and returns its output items. "+
			"Use it instead of your own tools for work you repeat, with a stable task name: cocon records each attempt as a trace, "+
			"and repeated, succeeded traces can become a reviewed workflow. The first call of an attempt has no traceId and returns one; "+
			"pass it on the later calls, and close the attempt with end_trace. If a published workflow does the job, run it instead. "+
			"This token may run: %s; with credentials: %s. Runs longer than %s return the execution ID; follow up with get_execution.",
			types, creds, t.cfg.RunWait)},
		func(ctx context.Context, _ *mcp.CallToolRequest, in callNodeIn) (*mcp.CallToolResult, any, error) {
			body := map[string]any{"type": in.Type, "task": in.Task}
			if in.Params != nil {
				body["params"] = in.Params
			}
			if len(in.Credentials) > 0 {
				body["credentials"] = in.Credentials
			}
			if in.Input != nil {
				body["input"] = in.Input
			}
			if in.TraceID != "" {
				if _, err := uuid.Parse(in.TraceID); err != nil {
					return nil, nil, fmt.Errorf("traceId %q is not a UUID", in.TraceID)
				}
				body["traceId"] = in.TraceID
			}
			var started struct {
				ExecutionID string          `json:"executionId"`
				TraceID     string          `json:"traceId"`
				NodeID      string          `json:"nodeId"`
				Approval    json.RawMessage `json:"approval"`
				// Workflow already does the task (ADR 0045 step 3).
				Workflow *struct {
					workflowSummary
					Regressed bool `json:"regressed"`
				} `json:"workflow"`
			}
			raw, err := t.api.do(ctx, "POST", "/v1/projects/"+t.project+"/actions", body)
			var ae *apiError
			if errorsAs(err, &ae) && ae.Status == 422 {
				return t.errorResult("the node's parameters or credentials are invalid; nothing ran", ae.Body)
			}
			if err == nil {
				err = json.Unmarshal(raw, &started)
			}
			if err != nil {
				return nil, nil, err
			}
			if len(started.Approval) > 0 { // an approval policy gates the action (ADR 0031)
				return t.result(raw, nil)
			}
			res, err := t.await(ctx, runResult{ExecutionID: started.ExecutionID, TraceID: started.TraceID},
				func(context.Context) (map[string]bool, error) { return map[string]bool{started.NodeID: true}, nil })
			if err != nil {
				return nil, nil, err
			}
			if started.Workflow != nil {
				res.Hint = t.taskHint(started.Workflow.workflowSummary, in.Task, started.Workflow.Regressed)
			}
			return t.json(res)
		})
	addTool(t, s, &mcp.Tool{Name: "end_trace",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: false, DestructiveHint: ptr(false)},
		Description: "Closes an attempt (trace) of call_node with its outcome: succeeded when the task was done, failed otherwise. " +
			"Only succeeded traces count as evidence for turning a task into a workflow. A trace without a call for 24 hours is closed as abandoned."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in endTraceIn) (*mcp.CallToolResult, any, error) {
			if _, err := uuid.Parse(in.TraceID); err != nil {
				return nil, nil, fmt.Errorf("traceId %q is not a UUID", in.TraceID)
			}
			body := map[string]any{"outcome": in.Outcome}
			if in.Note != "" {
				body["note"] = in.Note
			}
			return t.result(t.api.do(ctx, "POST", "/v1/projects/"+t.project+"/traces/"+in.TraceID+"/end", body))
		})
	addTool(t, s, &mcp.Tool{Name: "get_trace", Annotations: readOnly,
		Description: "A trace: its task, status, outcome note, and its executions in call order."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in traceIn) (*mcp.CallToolResult, any, error) {
			return t.get(ctx, "/v1/traces/%s", in.TraceID)
		})
}

// taskHint points an agent from step-by-step work to the workflow that does
// the same task.
func (t tools) taskHint(w workflowSummary, task string, regressed bool) string {
	if regressed {
		return fmt.Sprintf("The published workflow %q for the task %s is flagged as regressed: keep going with call_node and close the trace with end_trace. Succeeded traces are the evidence for a fixed version (propose_workflow, with an author token).",
			workflowLabel(w), task)
	}
	if id, err := uuid.Parse(w.ID); err == nil && t.p.Scope.Has(auth.CapInvoke) && t.p.MayInvoke(id) {
		return fmt.Sprintf("The published workflow %q does the task %s in one call. Next time use %s (or run_workflow) instead of these steps.",
			workflowLabel(w), task, ToolName(w))
	}
	return fmt.Sprintf("The published workflow %q does the task %s in one call, but this token may not run it. Tell your user that a token with the invoke capability could.",
		workflowLabel(w), task)
}
