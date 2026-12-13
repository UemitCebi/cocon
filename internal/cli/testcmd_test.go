package cli

import (
	"bytes"
	"context"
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
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store/storetest"
)

const repoSync = `{"schemaVersion":2,"name":"Sync","nodes":[
 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
 {"id":"get","name":"Get","type":"http.request@1","params":{"url":"https://example.invalid/items"},"settings":{}},
 {"id":"double","name":"Double","type":"core.set@1","params":{"fields":{"n":"{{ json.n * 2 }}"}},"settings":{}}],
 "connections":[{"from":"t","fromPort":"main","to":"get","toPort":"main"},{"from":"get","fromPort":"main","to":"double","toPort":"main"}]}`

const fixturePass = `{"pin":{"get":{"main":[{"n":1},{"n":2}]}},"expect":{"nodes":{"double":{"main":{"items":[{"n":2},{"n":4}]}}}}}`
const fixtureFail = `{"pin":{"get":{"main":[{"n":1}]}},"expect":{"nodes":{"double":{"main":{"items":[{"n":3}]}}}}}`

func TestValidateFixtures(t *testing.T) {
	dir := writeRepo(t, map[string]string{"workflows/jobs/sync.json": repoSync,
		"tests/jobs/sync/doubles.json": fixturePass, "tests/jobs/sync/unsafe.json": `{"expect":{}}`})
	var out bytes.Buffer
	err := validateRepo(&out, dir, "text")
	if err == nil || !strings.Contains(out.String(), "ok       jobs/sync (test doubles)") ||
		!strings.Contains(out.String(), "invalid  jobs/sync (test unsafe)") || !strings.Contains(out.String(), "listed in live: get") {
		t.Errorf("validate: %v\n%s", err, out.String())
	}
	// A fixture must belong to a workflow of the repository.
	stray := writeRepo(t, map[string]string{"workflows/jobs/sync.json": repoSync, "tests/jobs/gone/x.json": fixturePass})
	if _, err := loadRepo(stray); err == nil || !strings.Contains(err.Error(), "tests/<key>/<name>.json") {
		t.Errorf("stray fixture: %v", err)
	}
}

func TestTestCommand(t *testing.T) {
	st := storetest.Setup(t)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine, reg, vault := newEngine(config.Config{WorkerConcurrency: 1}, st, log)
	svc := auth.NewServiceWith(st, auth.Argon2Params{Memory: 1024, Time: 1, Threads: 1})
	srv := httptest.NewServer(api.NewHandler(log, api.Deps{DB: st, Auth: svc, Store: st, Engine: engine, Vault: vault, Registry: reg}))
	t.Cleanup(srv.Close)
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		_ = runner.NewWorker(engine, runner.WorkerConfig{ID: "w", Lease: 3 * time.Second, PollInterval: 50 * time.Millisecond}, log).Run(workerCtx)
		close(done)
	}()
	t.Cleanup(func() { stop(); <-done })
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
	if err := c.do(ctx, "POST", "/v1/projects", map[string]string{"name": "Ops"}, nil); err != nil {
		t.Fatal(err)
	}
	dir := writeRepo(t, map[string]string{"workflows/jobs/sync.json": repoSync, "cocon.json": `{"project":"Ops"}`,
		"tests/jobs/sync/doubles.json": fixturePass, "tests/jobs/sync/wrong.json": fixtureFail})

	var out bytes.Buffer
	err = testRepo(ctx, &out, dir, testFlags{})
	s := out.String()
	if err == nil || !strings.Contains(s, "PASS  jobs/sync/doubles") || !strings.Contains(s, "FAIL  jobs/sync/wrong") ||
		!strings.Contains(s, `double.main: item 0 is {"n":2}, want {"n":3}`) || !strings.Contains(s, "1 passed, 1 failed") {
		t.Errorf("test: %v\n%s", err, s)
	}
	out.Reset()
	if err := testRepo(ctx, &out, dir, testFlags{key: "jobs/none"}); err == nil || !strings.Contains(err.Error(), "no fixtures") {
		t.Errorf("--key without fixtures: %v", err)
	}
	if err := testRepo(ctx, &out, dir, testFlags{repoFlags: repoFlags{output: "json"}}); err == nil || !strings.Contains(out.String(), `"passed": false`) {
		t.Errorf("json: %v\n%s", err, out.String())
	}

	// --record writes a fixture from an execution of the deployed workflow.
	if err := deployRepo(ctx, io.Discard, dir, deployFlags{}, false); err != nil {
		t.Fatal(err)
	}
	var wfs struct {
		Items []struct {
			ID  string `json:"id"`
			Key string `json:"key"`
		} `json:"items"`
	}
	pid, err := c.projectID(ctx, "Ops")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.do(ctx, "GET", "/v1/projects/"+pid+"/workflows", nil, &wfs); err != nil || len(wfs.Items) != 1 {
		t.Fatalf("workflows %v %v", wfs, err)
	}
	var started struct {
		ExecutionID string `json:"executionId"`
	}
	if err := c.do(ctx, "POST", "/v1/workflows/"+wfs.Items[0].ID+"/executions", map[string]any{"version": "draft"}, &started); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		var ex struct {
			Status string `json:"status"`
		}
		if err := c.do(ctx, "GET", "/v1/executions/"+started.ExecutionID, nil, &ex); err != nil {
			t.Fatal(err)
		}
		if ex.Status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("execution did not finish")
		}
	}
	out.Reset()
	rec := testFlags{record: started.ExecutionID, name: "from-prod"}
	if err := recordFixture(ctx, &out, dir, rec); err != nil || !strings.Contains(out.String(), "tests/jobs/sync/from-prod.json") ||
		!strings.Contains(out.String(), "review it for personal data") {
		t.Fatalf("record: %v\n%s", err, out.String())
	}
	raw, err := os.ReadFile(filepath.Join(dir, "tests", "jobs", "sync", "from-prod.json"))
	if err != nil || !strings.Contains(string(raw), `"pin": {`) || !strings.Contains(string(raw), `"status": "failed"`) {
		t.Errorf("recorded file: %v\n%s", err, raw)
	}
	if err := recordFixture(ctx, io.Discard, dir, rec); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("overwrite: %v", err)
	}
	if err := validateRepo(io.Discard, dir, "text"); err != nil {
		t.Errorf("recorded fixture does not validate: %v", err)
	}
}
