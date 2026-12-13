package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"cocon.xebi.io/internal/audit"
)

// errNotAudited refuses a tool call whose audit event cannot be written.
var errNotAudited = errors.New("the action cannot be audited right now; try again later")

// addTool adds a tool whose every call is one audit event (ADR 0030). The
// API calls it makes carry the event as their parent, so changing ones are
// recorded as its children.
func addTool[In any](t tools, s *mcp.Server, tool *mcp.Tool, h mcp.ToolHandlerFor[In, any]) {
	mcp.AddTool(s, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		rec := t.cfg.Audit
		if rec == nil {
			return h(ctx, req, in)
		}
		var args json.RawMessage
		if req != nil && req.Params != nil {
			args = req.Params.Arguments
		}
		project := t.p.Scope.ProjectID
		b := audit.Begin{ID: uuid.Must(uuid.NewV7()), TenantID: t.p.TenantID, UserID: t.p.UserID, TokenID: t.p.TokenID,
			TokenKind: string(t.p.TokenKind), ProjectID: &project, Via: audit.ViaMCP, Action: "mcp " + tool.Name, Targets: argTargets(args)}
		for _, c := range t.p.Scope.Capabilities {
			b.Capabilities = append(b.Capabilities, string(c))
		}
		if err := rec.BeginEvent(ctx, b); err != nil {
			t.cfg.Log.ErrorContext(ctx, "audit event could not be written; tool call refused", "err", err, "tool", tool.Name)
			return nil, nil, errNotAudited
		}
		res, out, err := h(audit.WithParent(ctx, b.ID), req, in)
		end := audit.End{ID: b.ID, TenantID: t.p.TenantID, Targets: b.Targets, Status: 200}
		if len(args) > 0 {
			sum := sha256.Sum256(args)
			end.BodySHA256, end.BodyBytes = sum[:], int64(len(args))
		}
		switch {
		case err != nil:
			end.Status, end.ErrorCode, end.Error = 400, "tool_error", err.Error()
		case res != nil && res.IsError:
			end.Status, end.ErrorCode, end.Error = 400, "tool_error", resultText(res)
		}
		if len(end.Error) > 1000 {
			end.Error = end.Error[:1000] + "…"
		}
		if eerr := rec.EndEvent(context.WithoutCancel(ctx), end); eerr != nil {
			t.cfg.Log.ErrorContext(ctx, "audit event could not be completed", "err", eerr, "event", b.ID)
		}
		return res, out, err
	})
}

// argTargets picks the identifying arguments of a tool call: string
// values of keys ending in "Id" and "key".
func argTargets(args json.RawMessage) map[string]string {
	var m map[string]any
	out := map[string]string{}
	if json.Unmarshal(args, &m) != nil {
		return out
	}
	for k, v := range m {
		if s, ok := v.(string); ok && (strings.HasSuffix(k, "Id") || k == "key") && len(s) <= 200 {
			out[k] = s
		}
	}
	return out
}

func resultText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}
