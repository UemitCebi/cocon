package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/config"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
	"cocon.xebi.io/internal/workflow"
)

const runWF = `{"schemaVersion":2,"name":"demo","settings":{"vars":{"rate":0.5}},"nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"calc","name":"Calc","type":"core.code@1","params":{"code":"return items.map(i => ({ json: { id: i.json.id, half: i.json.n * $vars.rate } }));"},"settings":{}},
 {"id":"tag","name":"Tag","type":"core.set@1","params":{"fields":{"tagged":true}},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"calc","toPort":"main"},{"from":"calc","fromPort":"main","to":"tag","toPort":"main"}]}`

func testEnv(t *testing.T, st *store.Store, stdin string) (runEnv, *bytes.Buffer) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Config{WorkerConcurrency: 4}
	engine, reg, _ := newEngine(cfg, st, log)
	out := &bytes.Buffer{}
	return runEnv{store: st, engine: engine, registry: reg, log: log, concurrency: 4,
		stdin: strings.NewReader(stdin), stdout: out}, out
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "wf.json")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunWorkflow(t *testing.T) {
	st := storetest.Setup(t)
	ctx := context.Background()
	opts := func(file, input string) runOptions {
		return runOptions{file: file, input: input, tenant: "local", project: "local", timeout: time.Minute, format: "json", items: true}
	}

	t.Run("resolves portable references in the local project", func(t *testing.T) {
		env, _ := testEnv(t, st, "")
		wf := `{"schemaVersion":2,"name":"portable","nodes":[{"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"h","name":"Fetch","type":"http.request@1","params":{"url":"https://example.com"},"credentials":{"auth":{"name":"nope"}},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"h","toPort":"main"}]}`
		err := runWorkflow(ctx, opts(writeFile(t, wf), ""), env)
		if err == nil || !strings.Contains(err.Error(), "no credential named") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("succeeds and prints items with exact numbers", func(t *testing.T) {
		env, out := testEnv(t, st, "")
		if err := runWorkflow(ctx, opts(writeFile(t, runWF), `[{"id":9007199254740993,"n":3},{"id":2,"n":4}]`), env); err != nil {
			t.Fatal(err)
		}
		var res RunResult
		dec := json.NewDecoder(out)
		dec.UseNumber()
		if err := dec.Decode(&res); err != nil {
			t.Fatal(err)
		}
		if res.Status != "succeeded" || len(res.Nodes) != 3 {
			t.Fatalf("result %+v", res)
		}
		tag := res.Nodes[2]
		if tag.NodeID != "tag" || tag.ItemCounts["main"] != 2 || len(tag.Outputs["main"]) != 2 {
			t.Fatalf("tag %+v", tag)
		}
		first := tag.Outputs["main"][0]
		if first["tagged"] != true || first["half"].(json.Number).String() != "1.5" {
			t.Errorf("first item %v", first)
		}
		// Exact outside the Code node (JS numbers are doubles inside it).
		if id := res.Nodes[0].Outputs["main"][0]["id"].(json.Number).String(); id != "9007199254740993" {
			t.Errorf("trigger id %s", id)
		}
	})

	t.Run("same file reuses the workflow; stdin input", func(t *testing.T) {
		env, out := testEnv(t, st, `{"id":1,"n":2}`)
		if err := runWorkflow(ctx, opts(writeFile(t, runWF), "-"), env); err != nil {
			t.Fatal(err)
		}
		var a RunResult
		_ = json.Unmarshal(out.Bytes(), &a)
		env, out = testEnv(t, st, "")
		if err := runWorkflow(ctx, opts(writeFile(t, runWF), ""), env); err != nil {
			t.Fatal(err)
		}
		var b RunResult
		_ = json.Unmarshal(out.Bytes(), &b)
		if a.WorkflowID == "" || a.WorkflowID != b.WorkflowID || a.VersionID != b.VersionID || a.ExecutionID == b.ExecutionID {
			t.Errorf("runs a=%s/%s/%s b=%s/%s/%s", a.WorkflowID, a.VersionID, a.ExecutionID, b.WorkflowID, b.VersionID, b.ExecutionID)
		}
	})

	t.Run("failed execution returns an error and prints text", func(t *testing.T) {
		bad := strings.Replace(runWF, `$vars.rate`, `undefinedThing`, 1)
		env, out := testEnv(t, st, "")
		o := opts(writeFile(t, bad), `{"n":1}`)
		o.format = "text"
		err := runWorkflow(ctx, o, env)
		if err == nil || !strings.Contains(err.Error(), "failed") {
			t.Fatalf("err %v", err)
		}
		text := out.String()
		if !strings.Contains(text, "calc  failed") || !strings.Contains(text, "undefinedThing") {
			t.Errorf("text output:\n%s", text)
		}
	})

	t.Run("timeout cancels the execution", func(t *testing.T) {
		slow := `{"schemaVersion":2,"name":"slow","settings":{},"nodes":[
 {"id":"t","name":"t","type":"core.manualTrigger@1","settings":{}},
 {"id":"w","name":"w","type":"core.wait@1","params":{"seconds":5},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"w","toPort":"main"}]}`
		env, out := testEnv(t, st, "")
		o := opts(writeFile(t, slow), "")
		o.timeout = 500 * time.Millisecond
		start := time.Now()
		err := runWorkflow(ctx, o, env)
		if err == nil || !strings.Contains(err.Error(), "cancelled") {
			t.Fatalf("err %v", err)
		}
		if d := time.Since(start); d > 4*time.Second {
			t.Errorf("took %v", d)
		}
		if !strings.Contains(out.String(), `"status": "cancelled"`) {
			t.Errorf("output %s", out.String())
		}
	})

	t.Run("invalid workflow is rejected before anything is stored", func(t *testing.T) {
		env, _ := testEnv(t, st, "")
		err := runWorkflow(ctx, opts(writeFile(t, strings.Replace(runWF, "core.set@1", "core.nope@1", 1)), ""), env)
		if err == nil || !strings.Contains(err.Error(), "core.nope") {
			t.Fatalf("err %v", err)
		}
	})

	t.Run("worker leaves other tenants' runs alone", func(t *testing.T) {
		env, _ := testEnv(t, st, "")
		other, err := st.EnsureTenant(ctx, "other", "other")
		if err != nil {
			t.Fatal(err)
		}
		project, _ := st.EnsureProject(ctx, other, "p")
		def, err := workflow.Parse([]byte(runWF))
		if err != nil {
			t.Fatal(err)
		}
		wf := uuid.Must(uuid.NewV7())
		if err := st.EnsureWorkflow(ctx, other, project, wf, def.Name); err != nil {
			t.Fatal(err)
		}
		v, err := st.SaveVersion(ctx, other, wf, def, store.VersionDraftSnapshot, "", "")
		if err != nil {
			t.Fatal(err)
		}
		exec, err := env.engine.Start(ctx, runner.StartRequest{TenantID: other, WorkflowID: wf, VersionID: v})
		if err != nil {
			t.Fatal(err)
		}
		if err := runWorkflow(ctx, opts(writeFile(t, runWF), ""), env); err != nil {
			t.Fatal(err)
		}
		runs, err := st.NodeRuns(ctx, other, exec)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range runs {
			if r.NodeID == "calc" && r.Status != "queued" {
				t.Fatalf("other tenant's run was touched: %+v", r)
			}
		}
	})
}
