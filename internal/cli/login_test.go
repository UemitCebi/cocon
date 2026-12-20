package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"cocon.xebi.io/internal/api"
	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/config"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/store/storetest"
)

func TestNormalizeServerURL(t *testing.T) {
	for in, want := range map[string]string{
		"cocon.example.com":          "https://cocon.example.com",
		"https://Cocon.Example.com/": "https://cocon.example.com",
		"http://localhost:8080":      "http://localhost:8080",
		"https://example.com/cocon/": "https://example.com/cocon",
	} {
		if got, err := normalizeServerURL(in); err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "ftp://x", "https://", "https://x?y=1"} {
		if _, err := normalizeServerURL(in); err == nil {
			t.Errorf("%q: accepted", in)
		}
	}
	if !sameServer("cocon.example.com", "https://cocon.example.com/") || sameServer("https://a.example", "https://b.example") {
		t.Error("sameServer")
	}
}

func TestParseExpiry(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	if e, err := parseExpiry("never", now); err != nil || e != nil {
		t.Errorf("never: %v %v", e, err)
	}
	if e, err := parseExpiry("30d", now); err != nil || !e.Equal(now.Add(30*24*time.Hour)) {
		t.Errorf("30d: %v %v", e, err)
	}
	if e, err := parseExpiry("12h", now); err != nil || !e.Equal(now.Add(12*time.Hour)) {
		t.Errorf("12h: %v %v", e, err)
	}
	for _, s := range []string{"0d", "-1h", "soon", "d"} {
		if _, err := parseExpiry(s, now); err == nil {
			t.Errorf("%q: accepted", s)
		}
	}
}

func TestClientConfigPrecedence(t *testing.T) {
	t.Setenv("COCON_CONFIG_DIR", filepath.Join(t.TempDir(), "cocon")) // created by saveClientConfig
	t.Setenv("COCON_URL", "")
	t.Setenv("COCON_TOKEN", "")
	if _, err := newAPIClient(""); err == nil || !strings.Contains(err.Error(), "cocon login") {
		t.Errorf("no login: %v", err)
	}
	path, err := saveClientConfig(&clientConfig{URL: "https://cocon.example.com", Token: "cct_stored"})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode: %v %v", fi.Mode(), err)
		}
		if fi, err := os.Stat(filepath.Dir(path)); err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("dir mode: %v %v", fi.Mode(), err)
		}
	}
	c, err := newAPIClient("")
	if err != nil || c.base != "https://cocon.example.com" || c.token != "cct_stored" {
		t.Fatalf("stored: %+v %v", c, err)
	}
	// Environment wins.
	t.Setenv("COCON_TOKEN", "cct_env")
	if c, err := newAPIClient(""); err != nil || c.token != "cct_env" || c.base != "https://cocon.example.com" {
		t.Errorf("env token: %+v %v", c, err)
	}
	t.Setenv("COCON_TOKEN", "")
	// The stored token is never sent to another server.
	if _, err := newAPIClient("https://other.example.com"); err == nil || !strings.Contains(err.Error(), "is for https://cocon.example.com") {
		t.Errorf("other server: %v", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := newAPIClient(""); err == nil || !strings.Contains(err.Error(), "readable by others") {
			t.Errorf("open mode: %v", err)
		}
	}
}

func runCLI(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	cmd := NewRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

// TestLoginToAgentToken follows the engineer path of the launch plan:
// login, init, test, deploy, then an agent token for an MCP client.
func TestLoginToAgentToken(t *testing.T) {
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
	const password = "correct horse battery staple"
	if _, err := svc.BootstrapWith(ctx, auth.BootstrapInput{Slug: "acme", Name: "Acme", Email: "owner@example.com",
		Password: password, Project: "default", TokenTTL: time.Hour}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COCON_CONFIG_DIR", t.TempDir())
	t.Setenv("COCON_URL", "")
	t.Setenv("COCON_TOKEN", "")

	if _, err := runCLI(t, "wrong password\n", "login", srv.URL, "--tenant", "acme", "--email", "owner@example.com", "--password-stdin"); err == nil {
		t.Fatal("login with a wrong password succeeded")
	}
	out, err := runCLI(t, password+"\n", "login", srv.URL, "--tenant", "acme", "--email", "owner@example.com", "--password-stdin")
	if err != nil || !strings.Contains(out, "Logged in to "+srv.URL+" as owner@example.com") {
		t.Fatalf("login: %v\n%s", err, out)
	}
	first, _, err := loadClientConfig()
	if err != nil || !strings.HasPrefix(first.Token, "cct_") || first.TokenID == "" {
		t.Fatalf("stored: %+v %v", first, err)
	}
	// Only the personal token is left: the login session was revoked.
	c, err := newAPIClient("")
	if err != nil {
		t.Fatal(err)
	}
	var tokens struct {
		Items []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		} `json:"items"`
	}
	if err := c.do(ctx, "GET", "/v1/me/tokens", nil, &tokens); err != nil {
		t.Fatal(err)
	}
	for _, tk := range tokens.Items {
		if tk.Kind == "session" {
			t.Errorf("session left active: %+v", tokens.Items)
		}
	}
	// Logging in again revokes the replaced token.
	if out, err := runCLI(t, password+"\n", "login", srv.URL, "--tenant", "acme", "--email", "owner@example.com", "--password-stdin"); err != nil {
		t.Fatalf("second login: %v\n%s", err, out)
	}
	old := &apiClient{base: srv.URL, token: first.Token, http: http.DefaultClient}
	if err := old.do(ctx, "GET", "/v1/me", nil, nil); err == nil {
		t.Error("replaced token still works")
	}

	// init → test → deploy with the stored login only.
	dir := filepath.Join(t.TempDir(), "repo")
	if out, err := runCLI(t, "", "init", dir); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	if out, err := runCLI(t, "", "test", dir); err != nil || !strings.Contains(out, "1 passed") {
		t.Fatalf("test: %v\n%s", err, out)
	}
	if out, err := runCLI(t, "", "deploy", dir); err != nil {
		t.Fatalf("deploy: %v\n%s", err, out)
	}

	// An agent token with an MCP configuration that works.
	out, err = runCLI(t, "", "agent-token", "create", "--project", "default", "--capability", "author", "--client", "generic")
	if err != nil || !strings.Contains(out, "MCP endpoint: "+srv.URL+"/mcp") || !strings.Contains(out, "export COCON_AGENT_TOKEN=cca_") {
		t.Fatalf("agent-token create: %v\n%s", err, out)
	}
	agentToken := out[strings.Index(out, "cca_"):]
	agentToken = agentToken[:strings.IndexAny(agentToken, " \n")]
	init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/mcp", strings.NewReader(init))
	req.Header.Set("Authorization", "Bearer "+agentToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"serverInfo"`) {
		t.Errorf("MCP initialize with the printed token: %d %s", res.StatusCode, body)
	}
	out, err = runCLI(t, "", "agent-token", "create", "--project", "default", "--capability", "invoke",
		"--workflow", "hello", "--expires", "7d", "-o", "json")
	var created struct {
		ID        string   `json:"id"`
		Workflows []string `json:"workflows"`
		MCPURL    string   `json:"mcpUrl"`
	}
	if err != nil || json.Unmarshal([]byte(out), &created) != nil || len(created.Workflows) != 1 || created.MCPURL != srv.URL+"/mcp" {
		t.Fatalf("agent-token create json: %v\n%s", err, out)
	}
	if out, err := runCLI(t, "", "agent-token", "list", "--project", "default"); err != nil || strings.Count(out, "owner@example.com") != 2 {
		t.Errorf("list: %v\n%s", err, out)
	}
	if out, err := runCLI(t, "", "agent-token", "revoke", created.ID, "--project", "default"); err != nil {
		t.Errorf("revoke: %v\n%s", err, out)
	}

	// logout revokes the stored token and removes the file.
	last, path, _ := loadClientConfig()
	if out, err := runCLI(t, "", "logout"); err != nil || !strings.Contains(out, "Logged out") {
		t.Fatalf("logout: %v\n%s", err, out)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("config left: %v", err)
	}
	gone := &apiClient{base: srv.URL, token: last.Token, http: http.DefaultClient}
	if err := gone.do(ctx, "GET", "/v1/me", nil, nil); err == nil {
		t.Error("token works after logout")
	}
}

func TestPrintMCPConfigs(t *testing.T) {
	var out bytes.Buffer
	printMCPConfigs(&out, "all", "https://cocon.example.com/mcp", "cca_x")
	s := out.String()
	for _, want := range []string{
		`claude mcp add --transport http cocon https://cocon.example.com/mcp --header "Authorization: Bearer $COCON_AGENT_TOKEN"`,
		`"Authorization": "Bearer ${env:COCON_AGENT_TOKEN}"`,
		`"serverUrl": "https://cocon.example.com/mcp"`,
		`"Bearer ${input:cocon-token}"`,
		`codex mcp add cocon --url https://cocon.example.com/mcp --bearer-token-env-var COCON_AGENT_TOKEN`,
		"Header: Authorization: Bearer cca_x",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in\n%s", want, s)
		}
	}
	// Every JSON snippet parses.
	for _, block := range strings.Split(s, "\n# ") {
		if i := strings.Index(block, "\n{"); i >= 0 {
			var v any
			if err := json.Unmarshal([]byte(block[i+1:]), &v); err != nil {
				t.Errorf("invalid JSON in %q: %v", block[:i], err)
			}
		}
	}
	out.Reset()
	printMCPConfigs(&out, "codex", "https://x/mcp", "cca_x")
	if strings.Contains(out.String(), "cursor") || !strings.Contains(out.String(), "codex mcp add") {
		t.Errorf("one client: %s", out.String())
	}
}
