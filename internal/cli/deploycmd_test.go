package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/api"
	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/config"
	"cocon.xebi.io/internal/store/storetest"
)

const repoMain = `{"schemaVersion":2,"name":"Main","settings":{"errorWorkflow":"key:ops/alert"},"nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"x","name":"Child","type":"core.executeWorkflow@1","params":{"workflowId":"key:jobs/child"},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"x","toPort":"main"}]}`

const repoChild = `{"schemaVersion":2,"name":"Child","nodes":[{"id":"t","name":"Called","type":"core.workflowTrigger@1","settings":{}}],"connections":[]}`

const repoAlert = `{"schemaVersion":2,"name":"Alert","nodes":[{"id":"t","name":"On error","type":"core.errorTrigger@1","settings":{}}],"connections":[]}`

const repoTick = `{"schemaVersion":2,"name":"Tick","nodes":[
 {"id":"tick","name":"Tick","type":"core.scheduleTrigger@1","params":{"cron":"0 3 * * *"},"settings":{}},
 {"id":"n","name":"Next","type":"core.noop@1","settings":{}}],
 "connections":[{"from":"tick","fromPort":"main","to":"n","toPort":"main"}]}`

// writeRepo writes files (relative path → content) into a new directory.
func writeRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, c := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestValidateRepo(t *testing.T) {
	good := writeRepo(t, map[string]string{"workflows/app/main.json": repoMain, "workflows/jobs/child.json": repoChild,
		"workflows/ops/alert.json": repoAlert, "cocon.json": `{"project":"Billing"}`})
	var out bytes.Buffer
	if err := validateRepo(&out, good, "text"); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "ok       app/main") {
		t.Errorf("output %s", out.String())
	}

	// A reference to a key outside the repository, an unknown node type.
	bad := writeRepo(t, map[string]string{"workflows/app/main.json": repoMain, "workflows/jobs/child.json": strings.Replace(repoChild, "core.workflowTrigger@1", "core.nope@1", 1)})
	out.Reset()
	if err := validateRepo(&out, bad, "json"); err == nil {
		t.Fatal("invalid repository accepted")
	}
	var res struct {
		Valid     bool `json:"valid"`
		Workflows []struct {
			Key    string `json:"key"`
			Issues []struct {
				Message string `json:"message"`
			} `json:"issues"`
		} `json:"workflows"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.Valid || len(res.Workflows) != 2 {
		t.Fatalf("json %s: %v", out.String(), err)
	}
	if msg := res.Workflows[0].Issues[0].Message; !strings.Contains(msg, `"ops/alert"`) {
		t.Errorf("missing key: %s", msg)
	}
	if len(res.Workflows[1].Issues) == 0 {
		t.Error("unknown node type not reported")
	}

	for name, files := range map[string]map[string]string{
		"bad file name":    {"workflows/App Main.json": repoChild},
		"no workflows":     {"cocon.json": `{}`},
		"manifest unknown": {"workflows/a.json": repoChild, "cocon.json": `{"workflows":{"b":{"active":true}}}`},
		"manifest field":   {"workflows/a.json": repoChild, "cocon.json": `{"nope":1}`},
	} {
		if err := validateRepo(io.Discard, writeRepo(t, files), "text"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDeployCommands(t *testing.T) {
	st := storetest.Setup(t)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine, reg, vault := newEngine(config.Config{WorkerConcurrency: 1}, st, log)
	svc := auth.NewServiceWith(st, auth.Argon2Params{Memory: 1024, Time: 1, Threads: 1})
	srv := httptest.NewServer(api.NewHandler(log, api.Deps{DB: st, Auth: svc, Store: st, Engine: engine, Vault: vault, Registry: reg}))
	t.Cleanup(srv.Close)
	_, _, token, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("COCON_URL", srv.URL)
	t.Setenv("COCON_TOKEN", token)
	c, err := newAPIClient("")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.do(ctx, "POST", "/v1/projects", map[string]string{"name": "Billing"}, nil); err != nil {
		t.Fatal(err)
	}

	dir := writeRepo(t, map[string]string{"workflows/app/main.json": repoMain, "workflows/jobs/child.json": repoChild,
		"workflows/ops/alert.json": repoAlert, "workflows/jobs/tick.json": repoTick,
		"cocon.json": `{"project":"Billing","workflows":{"jobs/tick":{"active":true}}}`})
	plan := func(detailed bool) (string, error) {
		var out bytes.Buffer
		err := deployRepo(ctx, &out, dir, deployFlags{publish: true, detailed: detailed}, true)
		return out.String(), err
	}
	out, err := plan(true)
	var exit *ExitError
	if !errors.As(err, &exit) || exit.Code != 2 || strings.Join(strings.Fields(lineOf(out, "jobs/tick")), " ") != "jobs/tick create publish activate" {
		t.Fatalf("plan: %v\n%s", err, out)
	}

	// Activation needs --publish.
	if err := deployRepo(ctx, io.Discard, dir, deployFlags{}, false); err == nil || !strings.Contains(err.Error(), "--publish") {
		t.Errorf("activation without publish: %v", err)
	}
	var buf bytes.Buffer
	if err := deployRepo(ctx, &buf, dir, deployFlags{publish: true, message: "v1"}, false); err != nil || !strings.Contains(buf.String(), "Deployed.") {
		t.Fatalf("deploy: %v\n%s", err, buf.String())
	}
	if out, err := plan(true); err != nil || !strings.Contains(out, "No changes.") {
		t.Fatalf("plan after deploy: %v\n%s", err, out)
	}

	// An invalid file fails the deploy and prints the issues.
	broken := writeRepo(t, map[string]string{"workflows/app/main.json": strings.Replace(repoMain, "key:jobs/child", "key:jobs/gone", 1), "cocon.json": `{"project":"Billing"}`})
	buf.Reset()
	if err := deployRepo(ctx, &buf, broken, deployFlags{}, false); err == nil || !strings.Contains(buf.String(), `"jobs/gone"`) {
		t.Errorf("invalid deploy: %v\n%s", err, buf.String())
	}

	// Pull into an empty directory reproduces the repository.
	pulled := t.TempDir()
	buf.Reset()
	if err := pullRepo(ctx, &buf, pulled, repoFlags{project: "Billing"}, true); err != nil || !strings.Contains(buf.String(), "Wrote 4 workflow(s)") {
		t.Fatalf("pull: %v\n%s", err, buf.String())
	}
	raw, err := os.ReadFile(filepath.Join(pulled, "workflows", "app", "main.json"))
	if err != nil || !strings.Contains(string(raw), `"key:jobs/child"`) || !strings.Contains(string(raw), `"errorWorkflow": "key:ops/alert"`) {
		t.Errorf("pulled main: %v\n%s", err, raw)
	}
	manifest, _ := os.ReadFile(filepath.Join(pulled, "cocon.json"))
	if !strings.Contains(string(manifest), `"jobs/tick"`) || !strings.Contains(string(manifest), `"project": "Billing"`) {
		t.Errorf("pulled manifest %s", manifest)
	}
	dir = pulled
	if out, err := plan(true); err != nil || !strings.Contains(out, "No changes.") {
		t.Fatalf("plan of pulled repository: %v\n%s", err, out)
	}

	// An agent token under a deploy approval policy: the deploy waits, and
	// the CLI says so with exit code 3 instead of printing an empty plan.
	var projects struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := c.do(ctx, "GET", "/v1/projects", nil, &projects); err != nil || len(projects.Items) != 1 {
		t.Fatalf("projects: %v %v", err, projects)
	}
	pid := projects.Items[0].ID
	var issued struct {
		Token string `json:"token"`
	}
	if err := c.do(ctx, "POST", "/v1/projects/"+pid+"/agent-tokens", map[string]any{"name": "ci-agent", "capabilities": []string{"author"}}, &issued); err != nil {
		t.Fatal(err)
	}
	if err := c.do(ctx, "PUT", "/v1/projects/"+pid+"/approval-policies/deploy", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COCON_TOKEN", issued.Token)
	gated := writeRepo(t, map[string]string{"workflows/jobs/child.json": strings.Replace(repoChild, `"settings":{}`, `"settings":{"timeout":"1m"}`, 1),
		"cocon.json": `{"project":"Billing"}`})
	buf.Reset()
	err = deployRepo(ctx, &buf, gated, deployFlags{}, false)
	if !errors.As(err, &exit) || exit.Code != 3 || !strings.Contains(buf.String(), "waiting for approval") {
		t.Errorf("gated deploy: %v\n%s", err, buf.String())
	}
}

// lineOf returns the first line of s that starts with prefix.
func lineOf(s, prefix string) string {
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	return ""
}
