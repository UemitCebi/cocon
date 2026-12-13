package trigger_test

import (
	"encoding/json"
	"strings"
	"testing"

	"cocon.xebi.io/internal/trigger"
	"cocon.xebi.io/internal/workflow"
)

func hook(id string, params map[string]any, auth bool) workflow.Node {
	n := workflow.Node{ID: id, Type: "core.webhookTrigger@1", Name: id, Params: params}
	if auth {
		n.Credentials = map[string]workflow.CredentialRef{"auth": {ID: "x"}}
	}
	return n
}

func TestCollectWebhooks(t *testing.T) {
	def := &workflow.Definition{Nodes: []workflow.Node{
		hook("a", map[string]any{"path": "/orders/new/", "method": "put", "responseMode": "lastNode", "rateLimitPerMinute": json.Number("5")}, true),
		hook("b", nil, false),
		{ID: "c", Type: "core.noop@1"},
	}}
	set, issues := trigger.Collect(def)
	if issues.HasErrors() || len(issues) != 1 || issues[0].Code != trigger.CodeWebhookNoAuth || issues[0].Path != "nodes[1].credentials.auth" {
		t.Fatalf("issues = %v", issues)
	}
	if len(set.Webhooks) != 2 {
		t.Fatalf("webhooks = %+v", set.Webhooks)
	}
	a := set.Webhooks[0]
	if a.Path != "orders/new" || a.Method != "PUT" || a.ResponseMode != trigger.RespondLastNode || a.RateLimitPerMinute != 5 || !a.Auth || a.ResponseData != "firstItem" {
		t.Errorf("a = %+v", a)
	}
	b := set.Webhooks[1]
	if b.Path != "" || b.Method != "POST" || b.ResponseMode != trigger.RespondImmediately {
		t.Errorf("b = %+v", b)
	}
}

func TestCollectWebhookErrors(t *testing.T) {
	tests := []struct {
		name   string
		params map[string]any
		path   string
		msg    string
	}{
		{"expression path", map[string]any{"path": "{{ vars.p }}"}, "nodes[0].params.path", "literal"},
		{"bad path", map[string]any{"path": "a/../b"}, "nodes[0].params.path", "may contain"},
		{"bad chars", map[string]any{"path": "a b"}, "nodes[0].params.path", "may contain"},
		{"long path", map[string]any{"path": strings.Repeat("a", 201)}, "nodes[0].params.path", "may contain"},
		{"bad method", map[string]any{"method": "HEAD"}, "nodes[0].params.method", "must be one of"},
		{"bad mode", map[string]any{"responseMode": "later"}, "nodes[0].params.responseMode", "must be"},
		{"bad data", map[string]any{"responseData": "x"}, "nodes[0].params.responseData", "must be"},
		{"bad limit", map[string]any{"rateLimitPerMinute": 1.5}, "nodes[0].params.rateLimitPerMinute", "integer"},
		{"number path", map[string]any{"path": 5}, "nodes[0].params.path", "string"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, issues := trigger.Collect(&workflow.Definition{Nodes: []workflow.Node{hook("a", tt.params, true)}})
			if len(issues) != 1 || issues[0].Severity != workflow.SeverityError || issues[0].Path != tt.path || !strings.Contains(issues[0].Message, tt.msg) {
				t.Errorf("issues = %v", issues)
			}
		})
	}
}

func TestDuplicateRoutes(t *testing.T) {
	def := &workflow.Definition{Nodes: []workflow.Node{
		hook("a", map[string]any{"path": "x"}, true),
		hook("b", map[string]any{"path": "x"}, true),
		hook("c", map[string]any{"path": "x", "method": "GET"}, true),
	}}
	set, issues := trigger.Collect(def)
	if len(issues) != 1 || issues[0].Code != trigger.CodeWebhookDuplicate || issues[0].Path != "nodes[1].params.path" {
		t.Fatalf("issues = %v", issues)
	}
	if len(set.Webhooks) != 2 {
		t.Errorf("webhooks = %+v", set.Webhooks)
	}
}
