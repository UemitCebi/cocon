package deploy

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/workflow"
)

const mainWF = `{"schemaVersion":2,"name":"Main","settings":{"errorWorkflow":"key:ops/alert"},"nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"h","name":"Fetch","type":"http.request@1","params":{"url":"https://example.com"},"credentials":{"auth":{"name":"crm"}},"settings":{}},
 {"id":"x","name":"Child","type":"core.executeWorkflow@1","params":{"workflowId":"key:child"},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"h","toPort":"main"},{"from":"h","fromPort":"main","to":"x","toPort":"main"}]}`

const childWF = `{"schemaVersion":2,"name":"Child","nodes":[{"id":"t","name":"Called","type":"core.workflowTrigger@1","settings":{}}],"connections":[]}`

func noIssues(*workflow.Definition) workflow.Issues { return nil }

func TestKeys(t *testing.T) {
	for k, ok := range map[string]bool{"a": true, "billing/sync-invoices": true, "a1/b2/c-3": true,
		"": false, "A": false, "a//b": false, "/a": false, "a/": false, "-a": false, "a_b": false, "a.json": false, strings.Repeat("a", 201): false} {
		if ValidKey(k) != ok {
			t.Errorf("ValidKey(%q) = %v", k, !ok)
		}
	}
	for name, want := range map[string]string{"Sync new leads": "sync-new-leads", "  ÄÖ Report (daily)!": "report-daily", "???": "workflow"} {
		if got := SuggestKey(name); got != want || !ValidKey(got) {
			t.Errorf("SuggestKey(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestResolveAndPortable(t *testing.T) {
	def, err := workflow.Parse([]byte(mainWF))
	if err != nil {
		t.Fatal(err)
	}
	refs := Refs{Credentials: map[string]string{"crm": "11111111-1111-1111-1111-111111111111"},
		Workflows: map[string]string{"child": "22222222-2222-2222-2222-222222222222", "ops/alert": "33333333-3333-3333-3333-333333333333"}}
	if issues := Resolve(def, refs); len(issues) > 0 {
		t.Fatal(issues)
	}
	if def.Nodes[1].Credentials["auth"] != (workflow.CredentialRef{ID: refs.Credentials["crm"]}) ||
		def.Nodes[2].Params["workflowId"] != refs.Workflows["child"] || def.Settings.ErrorWorkflow != refs.Workflows["ops/alert"] {
		t.Fatalf("resolved %+v %+v %q", def.Nodes[1].Credentials, def.Nodes[2].Params, def.Settings.ErrorWorkflow)
	}
	Portable(def, refs)
	got, _ := def.Canonical()
	want, _ := mustParse(t, mainWF).Canonical()
	if string(got) != string(want) {
		t.Errorf("round trip:\n%s\n%s", got, want)
	}

	def = mustParse(t, mainWF)
	issues := Resolve(def, Refs{})
	if len(issues) != 3 {
		t.Errorf("unknown refs: %v", issues)
	}
	def = mustParse(t, strings.Replace(mainWF, `{"name":"crm"}`, `{"name":"crm","id":"x"}`, 1))
	if issues := Resolve(def, refs); len(issues) != 1 || !strings.Contains(issues[0].Message, "not both") {
		t.Errorf("both: %v", issues)
	}
	// Expressions are left alone.
	def = mustParse(t, strings.Replace(mainWF, `"key:child"`, `"{{ json.id }}"`, 1))
	_ = Resolve(def, refs)
	if def.Nodes[2].Params["workflowId"] != "{{ json.id }}" {
		t.Error("expression rewritten")
	}
}

func mustParse(t *testing.T, s string) *workflow.Definition {
	t.Helper()
	d, err := workflow.Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestMakePlan(t *testing.T) {
	creds := map[string]string{"crm": uuid.NewString()}
	alert := Current{ID: uuid.New(), Key: "ops/alert", Name: "Alert", DraftRevision: 3, Published: "sha256:old"}
	req := Request{Publish: true, Workflows: []Item{{Key: "main", Definition: json.RawMessage(mainWF)}, {Key: "child", Definition: json.RawMessage(childWF)}}}
	plan, err := MakePlan(req, []Current{alert}, creds, noIssues)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Valid || len(plan.Entries) != 2 || plan.Entries[0].Draft != Create || plan.Entries[0].Publish != Publish || !plan.Changes() {
		t.Fatalf("plan %+v", plan)
	}
	// New workflows get IDs up front, so references between them resolve.
	if plan.Entries[0].Def.Nodes[2].Params["workflowId"] != plan.Entries[1].WorkflowID.String() {
		t.Error("key reference to a workflow of the same deploy not resolved")
	}
	if len(plan.Unmanaged) != 1 || plan.Unmanaged[0] != "ops/alert" {
		t.Errorf("unmanaged %v", plan.Unmanaged)
	}

	// Against the deployed state: unchanged; a renamed workflow changes its
	// draft but not its content (no publish).
	main := plan.Entries[0]
	cur := []Current{alert, {ID: main.WorkflowID, Key: "main", Name: "Main", Draft: main.Def, DraftRevision: 1, Published: main.VersionID},
		{ID: plan.Entries[1].WorkflowID, Key: "child", Draft: plan.Entries[1].Def, DraftRevision: 1, Published: plan.Entries[1].VersionID, Active: true}}
	plan, err = MakePlan(req, cur, creds, noIssues)
	if err != nil || plan.Changes() || plan.Entries[0].Draft != Unchanged || plan.Entries[0].Publish != Unchanged {
		t.Fatalf("redeploy %+v %v", plan, err)
	}
	req.Workflows[0].Definition = json.RawMessage(strings.Replace(mainWF, `"name":"Main"`, `"name":"Main 2"`, 1))
	req.Activation = map[string]bool{"child": false, "main": true}
	plan, err = MakePlan(req, cur, creds, noIssues)
	if err != nil || plan.Entries[0].Draft != Update || plan.Entries[0].Publish != Unchanged || plan.Entries[0].BaseRevision != 1 ||
		plan.Entries[0].Activation != Activate || plan.Entries[1].Activation != Deactivate {
		t.Fatalf("rename %+v %v", plan.Entries, err)
	}

	// Activating without any published version is an issue.
	plan, _ = MakePlan(Request{Workflows: []Item{{Key: "child", Definition: json.RawMessage(childWF)}}, Activation: map[string]bool{"child": true}}, nil, nil, noIssues)
	if plan.Valid {
		t.Error("activation without a published version accepted")
	}
	// Compile issues and unknown references make the plan invalid.
	plan, _ = MakePlan(Request{Workflows: []Item{{Key: "main", Definition: json.RawMessage(mainWF)}}}, nil, nil, noIssues)
	if plan.Valid || len(plan.Entries[0].Issues) != 3 {
		t.Errorf("unknown refs: %+v", plan.Entries[0].Issues)
	}
	plan, _ = MakePlan(Request{Workflows: []Item{{Key: "child", Definition: json.RawMessage(`{"schemaVersion":2,"nope":1}`)}}}, nil, nil, noIssues)
	if plan.Valid {
		t.Error("malformed definition accepted")
	}
	failing := func(*workflow.Definition) workflow.Issues {
		return workflow.Issues{{Severity: workflow.SeverityError, Code: "x", Message: "bad"}}
	}
	if plan, _ = MakePlan(Request{Workflows: []Item{{Key: "child", Definition: json.RawMessage(childWF)}}}, nil, nil, failing); plan.Valid {
		t.Error("compile errors accepted")
	}

	for name, r := range map[string]Request{
		"empty":              {},
		"bad key":            {Workflows: []Item{{Key: "Bad Key", Definition: json.RawMessage(childWF)}}},
		"duplicate":          {Workflows: []Item{{Key: "a", Definition: json.RawMessage(childWF)}, {Key: "a", Definition: json.RawMessage(childWF)}}},
		"foreign activation": {Workflows: []Item{{Key: "a", Definition: json.RawMessage(childWF)}}, Activation: map[string]bool{"b": true}},
	} {
		if _, err := MakePlan(r, nil, nil, noIssues); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
