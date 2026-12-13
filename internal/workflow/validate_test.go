package workflow_test

import (
	"errors"
	"testing"

	"cocon.xebi.io/internal/workflow"
	"cocon.xebi.io/internal/workflow/workflowtest"
)

func TestValidateValid(t *testing.T) {
	def := workflowtest.Def([]string{"t:trigger", "i:if", "a:set", "b:set", "m:merge"},
		"t.main>i.main", "i.true>a.main", "i.false>b.main", "a.main>m.input1", "b.main>m.input2")
	def.Settings = workflow.Settings{Timezone: "Europe/Berlin", SaveData: "errorsOnly", Timeout: "30m", ErrorWorkflow: "0193b0c4-1c2d-7e3f-8a9b-0c1d2e3f4a5b"}
	def.Nodes[2].Settings = workflow.NodeSettings{OnError: "continue", Timeout: "10s",
		Retry: &workflow.Retry{MaxAttempts: 3, Backoff: "fixed", InitialDelay: "2s", MaxDelay: "1m"}}
	if issues := workflow.Validate(def, workflowtest.Types()); len(issues) != 0 {
		t.Fatalf("expected no issues, got %v", issues)
	}
}

func TestValidateIssues(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(d *workflow.Definition)
		code   string
		path   string
		sev    workflow.Severity
	}{
		{"missing name", func(d *workflow.Definition) { d.Name = " " }, workflow.CodeRequired, "name", workflow.SeverityError},
		{"bad schema", func(d *workflow.Definition) { d.SchemaVersion = 7 }, workflow.CodeInvalidValue, "schemaVersion", workflow.SeverityError},
		{"bad timezone", func(d *workflow.Definition) { d.Settings.Timezone = "Mars/Base" }, workflow.CodeInvalidValue, "settings.timezone", workflow.SeverityError},
		{"bad saveData", func(d *workflow.Definition) { d.Settings.SaveData = "some" }, workflow.CodeInvalidValue, "settings.saveData", workflow.SeverityError},
		{"bad timeout", func(d *workflow.Definition) { d.Settings.Timeout = "forever" }, workflow.CodeInvalidValue, "settings.timeout", workflow.SeverityError},
		{"bad errorWorkflow", func(d *workflow.Definition) { d.Settings.ErrorWorkflow = "wf-1" }, workflow.CodeInvalidValue, "settings.errorWorkflow", workflow.SeverityError},
		{"missing id", func(d *workflow.Definition) { d.Nodes[1].ID = "" }, workflow.CodeRequired, "nodes[1].id", workflow.SeverityError},
		{"bad id", func(d *workflow.Definition) { d.Nodes[1].ID = "a b" }, workflow.CodeInvalidFormat, "nodes[1].id", workflow.SeverityError},
		{"duplicate id", func(d *workflow.Definition) { d.Nodes[1].ID = "t" }, workflow.CodeDuplicate, "nodes[1].id", workflow.SeverityError},
		{"duplicate name", func(d *workflow.Definition) { d.Nodes[1].Name = "t" }, workflow.CodeDuplicate, "nodes[1].name", workflow.SeverityError},
		{"missing name", func(d *workflow.Definition) { d.Nodes[1].Name = "" }, workflow.CodeRequired, "nodes[1].name", workflow.SeverityError},
		{"bad type", func(d *workflow.Definition) { d.Nodes[1].Type = "set" }, workflow.CodeInvalidFormat, "nodes[1].type", workflow.SeverityError},
		{"unknown type", func(d *workflow.Definition) { d.Nodes[1].Type = "acme.thing@1" }, workflow.CodeUnknownType, "nodes[1].type", workflow.SeverityError},
		{"no trigger", func(d *workflow.Definition) { d.Nodes[0].Type = "core.noop@1" }, workflow.CodeNoTrigger, "nodes", workflow.SeverityError},
		{"empty credential", func(d *workflow.Definition) { d.Nodes[1].Credentials = map[string]workflow.CredentialRef{"auth": {}} }, workflow.CodeRequired, "nodes[1].credentials.auth.id", workflow.SeverityError},
		{"bad onError", func(d *workflow.Definition) { d.Nodes[1].Settings.OnError = "ignore" }, workflow.CodeInvalidValue, "nodes[1].settings.onError", workflow.SeverityError},
		{"trigger errorOutput", func(d *workflow.Definition) { d.Nodes[0].Settings.OnError = "errorOutput" }, workflow.CodeInvalidValue, "nodes[0].settings.onError", workflow.SeverityError},
		{"retry attempts", func(d *workflow.Definition) { d.Nodes[1].Settings.Retry = &workflow.Retry{MaxAttempts: 11} }, workflow.CodeInvalidValue, "nodes[1].settings.retry.maxAttempts", workflow.SeverityError},
		{"retry backoff", func(d *workflow.Definition) {
			d.Nodes[1].Settings.Retry = &workflow.Retry{MaxAttempts: 2, Backoff: "random"}
		}, workflow.CodeInvalidValue, "nodes[1].settings.retry.backoff", workflow.SeverityError},
		{"node timeout", func(d *workflow.Definition) { d.Nodes[1].Settings.Timeout = "-1s" }, workflow.CodeInvalidValue, "nodes[1].settings.timeout", workflow.SeverityError},
		{"unknown node", func(d *workflow.Definition) { d.Connections[0].To = "ghost" }, workflow.CodeUnknownNode, "connections[0].to", workflow.SeverityError},
		{"unknown out port", func(d *workflow.Definition) { d.Connections[0].FromPort = "out" }, workflow.CodeUnknownPort, "connections[0].fromPort", workflow.SeverityError},
		{"unknown in port", func(d *workflow.Definition) { d.Connections[0].ToPort = "in" }, workflow.CodeUnknownPort, "connections[0].toPort", workflow.SeverityError},
		{"error port without errorOutput", func(d *workflow.Definition) {
			d.Connections = append(d.Connections, workflow.Connection{From: "a", FromPort: "error", To: "b", ToPort: "main"})
		}, workflow.CodeUnknownPort, "connections[2].fromPort", workflow.SeverityError},
		{"duplicate connection", func(d *workflow.Definition) { d.Connections = append(d.Connections, d.Connections[0]) }, workflow.CodeDuplicate, "connections[2]", workflow.SeverityError},
		{"self loop", func(d *workflow.Definition) {
			d.Connections = append(d.Connections, workflow.Connection{From: "a", FromPort: "main", To: "a", ToPort: "main"})
		}, workflow.CodeSelfLoop, "connections[2]", workflow.SeverityError},
		{"expression syntax", func(d *workflow.Definition) {
			d.Nodes[1].Params = map[string]any{"fields": map[string]any{"x": "{{ json. }}"}}
		}, workflow.CodeExpression, "nodes[1].params.fields", workflow.SeverityError},
		{"expression unknown name", func(d *workflow.Definition) { d.Nodes[1].Params = map[string]any{"v": "{{ jsn.a }}"} }, workflow.CodeExpression, "nodes[1].params.v", workflow.SeverityError},
		{"n8n expression prefix", func(d *workflow.Definition) {
			d.Nodes[1].Params = map[string]any{"fields": map[string]any{"gross": "={{ json.net * 1.19 }}"}}
		}, workflow.CodeExpressionPrefix, "nodes[1].params.fields.gross", workflow.SeverityWarning},
		{"expression in vars", func(d *workflow.Definition) { d.Settings.Vars = map[string]any{"u": "{{ json.a }}"} }, workflow.CodeInvalidValue, "settings.vars.u", workflow.SeverityError},
		{"dynamic outputs", func(d *workflow.Definition) { d.Nodes[1].Type = "test.switch@1"; d.Connections[1].FromPort = "nope" }, workflow.CodeUnknownPort, "connections[1].fromPort", workflow.SeverityError},
		{"param validator", func(d *workflow.Definition) { d.Nodes[1].Type = "test.strict@1" }, workflow.CodeInvalidValue, "nodes[1].params", workflow.SeverityError},
		{"dynamic outputs error", func(d *workflow.Definition) {
			d.Nodes[1].Type = "test.switch@1"
			d.Nodes[1].Params = map[string]any{"bad": true}
		}, workflow.CodeInvalidValue, "nodes[1].params", workflow.SeverityError},
		{"unused error output", func(d *workflow.Definition) { d.Nodes[1].Settings.OnError = "errorOutput" }, workflow.CodeUnusedErrorOutput, "nodes[1].settings.onError", workflow.SeverityWarning},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def := workflowtest.Def([]string{"t:trigger", "a:set", "b:set"}, "t.main>a.main", "a.main>b.main")
			tt.mutate(def)
			issues := workflow.Validate(def, workflowtest.Types().Register(switchType).Register(strictType))
			for _, i := range issues {
				if i.Code == tt.code && i.Path == tt.path && i.Severity == tt.sev {
					return
				}
			}
			t.Fatalf("want %s %s at %s, got %v", tt.sev, tt.code, tt.path, issues)
		})
	}
}

// switchType derives its outputs from params: one port "out" plus "fallback".
var switchType = workflow.TypeInfo{
	Ref: workflow.TypeRef{Name: "test.switch", Version: 1}, Inputs: []string{"main"},
	OutputsFor: func(p map[string]any) ([]string, error) {
		if p["bad"] != nil {
			return nil, errors.New("bad rules")
		}
		return []string{"out", "fallback"}, nil
	},
}

// strictType rejects every params value.
var strictType = workflow.TypeInfo{
	Ref: workflow.TypeRef{Name: "test.strict", Version: 1}, Inputs: []string{"main"}, Outputs: []string{"main"},
	ValidateParams: func(map[string]any) error { return errors.New("never valid") },
}

func TestDynamicOutputsValid(t *testing.T) {
	def := workflowtest.Def([]string{"t:trigger", "s:test.switch@1", "b:set"}, "t.main>s.main", "s.out>b.main")
	if issues := workflow.Validate(def, workflowtest.Types().Register(switchType)); len(issues) != 0 {
		t.Fatalf("unexpected issues: %v", issues)
	}
}

func TestErrorOutputConnected(t *testing.T) {
	def := workflowtest.Def([]string{"t:trigger", "a:http", "b:set"}, "t.main>a.main", "a.error>b.main")
	def.Nodes[1].Settings.OnError = "errorOutput"
	if issues := workflow.Validate(def, workflowtest.Types()); len(issues) != 0 {
		t.Fatalf("expected no issues, got %v", issues)
	}
}

func TestIssuesErr(t *testing.T) {
	warnOnly := workflow.Issues{{Severity: workflow.SeverityWarning, Code: "x"}}
	if warnOnly.Err() != nil || warnOnly.HasErrors() {
		t.Error("warnings alone must not be an error")
	}
	withErr := append(warnOnly, workflow.Issue{Severity: workflow.SeverityError, Code: "y", Path: "p", Message: "m"})
	var ve *workflow.ValidationError
	if err := withErr.Err(); !errors.As(err, &ve) || len(ve.Issues) != 2 {
		t.Fatalf("expected ValidationError with all issues, got %v", err)
	}
}
