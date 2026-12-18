package testrun_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/testrun"
	"cocon.xebi.io/internal/workflow"
)

// flow: t → fetch (HTTP, side effect) → check (If) → tag (Set) on true;
// fetch and check also feed merge (two inputs).
const flow = `{"schemaVersion":2,"name":"Leads","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"fetch","name":"Fetch","type":"http.request@1","params":{"url":"https://example.com"},"settings":{"retry":{"maxAttempts":3}}},
 {"id":"check","name":"New?","type":"core.if@1","params":{"condition":"{{ json.status == 'new' }}"},"settings":{}},
 {"id":"tag","name":"Tag","type":"core.set@1","params":{"fields":{"tagged":true}},"settings":{}},
 {"id":"merge","name":"Merge","type":"core.merge@1","settings":{}}],
 "connections":[
  {"from":"t","fromPort":"main","to":"fetch","toPort":"main"},
  {"from":"fetch","fromPort":"main","to":"check","toPort":"main"},
  {"from":"check","fromPort":"true","to":"tag","toPort":"main"},
  {"from":"fetch","fromPort":"main","to":"merge","toPort":"input1"},
  {"from":"tag","fromPort":"main","to":"merge","toPort":"input2"}]}`

func setup(t *testing.T) (*workflow.Definition, *registry.Registry) {
	t.Helper()
	def, err := workflow.Parse([]byte(flow))
	if err != nil {
		t.Fatal(err)
	}
	return def, registry.New().Register(core.All()...).Register(httpnode.New(http.DefaultClient), testrun.Pinned{})
}

func fixture(t *testing.T, s string) *testrun.Fixture {
	t.Helper()
	f, err := testrun.ParseFixture([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestParseFixture(t *testing.T) {
	f := fixture(t, `{"input":{"id":1},"pin":{"fetch":{"main":[{"id":1}]}},"timeout":"10s",
		"expect":{"nodes":{"tag":{"ran":true,"error":"x","main":{"count":1,"items":[{"n":1.50}],"match":"subset"}}}}}`)
	tag := f.Expect.Nodes["tag"]
	if tag.Ran == nil || !*tag.Ran || tag.Error != "x" || *tag.Ports["main"].Count != 1 || tag.Ports["main"].Match != "subset" {
		t.Errorf("parsed %+v", tag)
	}
	if n := tag.Ports["main"].Items[0]["n"]; n != json.Number("1.50") {
		t.Errorf("numbers must stay exact: %#v", n)
	}
	for _, bad := range []string{
		`{"expect":{},"extra":1}`,
		`{"expect":{"status":"done"}}`,
		`{"expect":{},"timeout":"10m"}`,
		`{"expect":{"nodes":{"a":{"main":{}}}}}`,
		`{"expect":{"nodes":{"a":{"main":{"count":1,"match":"fuzzy"}}}}}`,
		`{"expect":{}} {}`,
		`{"pin":{"f":{"main":[{"$binary":{"data":{"fileName":"a"}}}]}},"expect":{}}`,
		`{"pin":{"f":{"main":[{"$binary":{"data":{"text":"a","base64":"YQ=="}}}]}},"expect":{}}`,
		`{"pin":{"f":{"main":[{"$binary":{"data":{"base64":"!!"}}}]}},"expect":{}}`,
		`{"pin":{"f":{"main":[{"$binary":{"data":{"text":"a","size":1}}}]}},"expect":{}}`,
		`{"pin":{"f":{"main":[{"$binary":{"data":{"text":"a","extra":1}}}]}},"expect":{}}`,
		`{"pin":{"f":{"main":[{"$binary":"x"}]}},"expect":{}}`,
		`{"input":[{"$binary":{"data":{"text":"a"}}}],"expect":{}}`,
		`{"expect":{"nodes":{"a":{"main":{"items":[{"$binary":{"data":{"size":"big"}}}]}}}}}`,
	} {
		if _, err := testrun.ParseFixture([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestPrepare(t *testing.T) {
	def, reg := setup(t)
	f := fixture(t, `{"pin":{"fetch":{"main":[{"status":"new","note":"{{ not an expression }}"}]},"merge":{"main":[]}},"expect":{}}`)
	c, err := testrun.NewCase("app/leads", "new", def, f, reg)
	if err != nil {
		t.Fatal(err)
	}
	got := c.Prepared.Def
	byID := map[string]workflow.Node{}
	for _, n := range got.Nodes {
		byID[n.ID] = n
	}
	if fetch := byID["fetch"]; fetch.Type != testrun.PinnedType || fetch.Settings.Retry != nil || len(fetch.Params) != 2 {
		t.Errorf("fetch not pinned: %+v", fetch)
	}
	// Merge must still run without input, and its inputs collapse to main.
	if m := byID["merge"]; !m.Settings.AlwaysRun {
		t.Errorf("merge lost its run policy: %+v", m.Settings)
	}
	if !slices.Contains(got.Connections, workflow.Connection{From: "tag", FromPort: "main", To: "merge", ToPort: "main"}) {
		t.Errorf("connections %+v", got.Connections)
	}
	if byID["tag"].Type != "core.set@1" || def.Nodes[1].Type != "http.request@1" {
		t.Error("unpinned nodes or the original changed")
	}
	if c.Prepared.UsesCredentials || got.Settings.SaveData != "all" {
		t.Errorf("prepared %+v", c.Prepared)
	}

	for name, tc := range map[string]struct{ fixture, err string }{
		"side effect":    {`{"expect":{}}`, "must be pinned or listed in live: fetch"},
		"live":           {`{"live":["fetch"],"expect":{}}`, ""},
		"unknown pin":    {`{"pin":{"nope":{}},"expect":{}}`, `pin: unknown node "nope"`},
		"unknown expect": {`{"live":["fetch"],"expect":{"nodes":{"nope":{"ran":true}}}}`, `expect: unknown node "nope"`},
		"trigger":        {`{"live":["fetch"],"pin":{"t":{}},"expect":{}}`, "trigger and cannot be pinned"},
		"bad port":       {`{"pin":{"fetch":{"other":[]}},"expect":{}}`, `no output port "other"`},
		"pin and live":   {`{"pin":{"fetch":{}},"live":["fetch"],"expect":{}}`, "both pinned and live"},
	} {
		_, err := testrun.NewCase("k", "n", def, fixture(t, tc.fixture), reg)
		if (tc.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if issues := testrun.RejectPinned(got); len(issues) != 2 {
		t.Errorf("RejectPinned: %v", issues)
	}
}

func TestPinnedOutputs(t *testing.T) {
	ports, err := testrun.Pinned{}.OutputPorts(map[string]any{"ports": []any{"true", "false"}})
	if err != nil || len(ports) != 2 || ports[1].Name != "false" {
		t.Errorf("%v %v", ports, err)
	}
}

func TestCheck(t *testing.T) {
	f := fixture(t, `{"expect":{"nodes":{
		"tag":{"ran":true,"main":{"items":[{"id":1,"tagged":true}],"match":"subset"}},
		"exact":{"main":{"items":[{"n":1.0,"list":[1,"a"]}]}},
		"skip":{"ran":false},
		"boom":{"error":"timeout"},
		"count":{"main":{"count":2}}}}}`)
	num := func(s string) json.Number { return json.Number(s) }
	pass := testrun.Observed{Status: "succeeded", Nodes: map[string]*testrun.ObservedNode{
		"tag":   {Ran: true, Outputs: map[string][]map[string]any{"main": {{"id": num("1"), "tagged": true, "extra": "x"}}}},
		"exact": {Ran: true, Outputs: map[string][]map[string]any{"main": {{"n": num("1"), "list": []any{num("1.00"), "a"}}}}},
		"boom":  {Ran: true, Errors: []string{"request timeout after 5s"}},
		"count": {Ran: true, Outputs: map[string][]map[string]any{"main": {{}, {}}}},
	}}
	if fails := testrun.Check(f.Expect, pass); len(fails) != 0 {
		t.Fatalf("unexpected failures: %v", fails)
	}
	fail := testrun.Observed{Status: "failed", Error: "node boom failed", Nodes: map[string]*testrun.ObservedNode{
		"tag":   {Ran: true, Outputs: map[string][]map[string]any{"main": {{"id": num("2"), "tagged": true}}}},
		"exact": {Ran: true, Outputs: map[string][]map[string]any{"main": {{"n": num("1"), "list": []any{num("1"), "a"}, "more": true}}}},
		"skip":  {Ran: true},
		"count": {Ran: true, Outputs: map[string][]map[string]any{"main": {{}}}},
	}}
	var msgs []string
	for _, x := range testrun.Check(f.Expect, fail) {
		msgs = append(msgs, x.String())
	}
	want := []string{
		"execution failed, want succeeded: node boom failed",
		`boom: no error containing "timeout"`,
		"count.main: 1 items, want 2",
		`exact.main: item 0 is {"list":[1,"a"],"more":true,"n":1}, want {"list":[1,"a"],"n":1.0}`,
		"skip: ran, want not run",
		`tag.main: item 0 is {"id":2,"tagged":true}, want {"id":1,"tagged":true}`,
	}
	if !slices.Equal(msgs, want) {
		t.Errorf("failures:\n%s\nwant:\n%s", strings.Join(msgs, "\n"), strings.Join(want, "\n"))
	}
}

func TestRecordRuns(t *testing.T) {
	def, reg := setup(t)
	items := func(xs ...map[string]any) []map[string]any { return xs }
	runs := []testrun.RecordedRun{
		{NodeID: "t", Status: "succeeded", Outputs: map[string][]map[string]any{"main": items(map[string]any{"q": "x"})}},
		{NodeID: "fetch", Status: "succeeded", Outputs: map[string][]map[string]any{"main": items(map[string]any{"id": json.Number("1"), "status": "new"})}},
		{NodeID: "check", Status: "succeeded", Outputs: map[string][]map[string]any{
			"true": items(map[string]any{"id": json.Number("1"), "status": "new"}), "false": {}}},
		{NodeID: "tag", Status: "succeeded", Outputs: map[string][]map[string]any{"main": items(map[string]any{"id": json.Number("1"), "tagged": true})}},
	}
	rec, err := testrun.RecordRuns(def, reg, "succeeded", runs)
	if err != nil {
		t.Fatal(err)
	}
	f := rec.Fixture
	if f.Trigger != "t" || string(f.Input) != `[{"q":"x"}]` || len(f.Pin["fetch"]["main"]) != 1 || len(rec.Warnings) != 0 {
		t.Errorf("recorded %+v, warnings %v", f, rec.Warnings)
	}
	if merge := f.Expect.Nodes["merge"]; merge.Ran == nil || *merge.Ran {
		t.Errorf("merge did not run: %+v", merge)
	}
	if check := f.Expect.Nodes["check"]; *check.Ports["false"].Count != 0 || len(check.Ports["true"].Items) != 1 {
		t.Errorf("check %+v", check)
	}
	// The recorded fixture is valid as written to a file.
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	back := fixture(t, string(raw))
	if _, err := testrun.NewCase("k", "n", def, back, reg); err != nil {
		t.Errorf("recorded fixture does not prepare: %v\n%s", err, raw)
	}
	if fails := testrun.Check(back.Expect, testrun.Observed{Status: "succeeded", Nodes: map[string]*testrun.ObservedNode{
		"fetch": {Ran: true}, "check": {Ran: true, Outputs: map[string][]map[string]any{"true": runs[2].Outputs["true"]}},
		"tag": {Ran: true, Outputs: runs[3].Outputs},
	}}); len(fails) != 0 {
		t.Errorf("replay of the same run fails: %v", fails)
	}

	// A side-effect node that ran twice or failed is reported.
	runs = append(runs, testrun.RecordedRun{NodeID: "fetch", Status: "failed", Error: "boom"})
	if rec, err = testrun.RecordRuns(def, reg, "failed", runs); err != nil || len(rec.Warnings) != 1 || !strings.Contains(rec.Warnings[0], "ran 2 times") {
		t.Errorf("warnings %v %v", rec, err)
	}
	if _, err := testrun.RecordRuns(def, reg, "succeeded", runs[1:]); err == nil {
		t.Error("recorded without a trigger run")
	}
}

func TestPinnedBinaryLimit(t *testing.T) {
	big := strings.Repeat("x", testrun.MaxPinnedBinary/2+1)
	f := `{"pin":{"f":{"main":[{"$binary":{"a":{"text":"` + big + `"},"b":{"text":"` + big + `"}}}]}},"expect":{}}`
	if _, err := testrun.ParseFixture([]byte(f)); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Errorf("limit: %v", err)
	}
}

func TestCheckBinary(t *testing.T) {
	sum := sha256.Sum256([]byte("a,b\n"))
	ref := map[string]any{"id": "sha256:" + hex.EncodeToString(sum[:]), "size": json.Number("4"), "fileName": "x.csv", "mimeType": "text/csv"}
	obs := testrun.Observed{Status: "succeeded", Nodes: map[string]*testrun.ObservedNode{
		"n": {Ran: true, Outputs: map[string][]map[string]any{"main": {{"k": json.Number("1"), "$binary": map[string]any{"data": ref}}}}},
	}}
	for _, c := range []struct{ expect, fail string }{
		{`{"items":[{"k":1}]}`, ""},
		{`{"items":[{"k":1,"$binary":{"data":{"text":"a,b\n","fileName":"x.csv","mimeType":"text/csv","size":4}}}]}`, ""},
		{`{"items":[{"$binary":{"data":{"base64":"YSxiCg=="}}}],"match":"subset"}`, ""},
		{`{"items":[{"k":1,"$binary":{}}]}`, "binary data data, want none"},
		{`{"items":[{"k":1,"$binary":{"data":{"text":"a,c\n"}}}]}`, `binary data "data": content differs (size 4, want 4)`},
		{`{"items":[{"k":1,"$binary":{"data":{"fileName":"y.csv"}}}]}`, `binary data "data": fileName x.csv, want "y.csv"`},
		{`{"items":[{"k":1,"$binary":{"data":{"mimeType":"text/plain"}}}]}`, `binary data "data": mimeType text/csv, want "text/plain"`},
		{`{"items":[{"k":1,"$binary":{"data":{"size":5}}}]}`, `binary data "data": size 4, want 5`},
		{`{"items":[{"$binary":{"file":{}}}],"match":"subset"}`, `no binary data "file" (has data)`},
	} {
		f := fixture(t, `{"expect":{"nodes":{"n":{"main":`+c.expect+`}}}}`)
		fails := testrun.Check(f.Expect, obs)
		switch {
		case c.fail == "" && len(fails) > 0:
			t.Errorf("%s: unexpected %v", c.expect, fails)
		case c.fail != "" && (len(fails) != 1 || fails[0].Message != "item 0: "+c.fail):
			t.Errorf("%s: failures %v, want %q", c.expect, fails, c.fail)
		}
	}
}
