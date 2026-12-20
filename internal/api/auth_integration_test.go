package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/api"
	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/crypto"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/engine/runner"
	"cocon.xebi.io/internal/nodes/codenode"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/store"
	"cocon.xebi.io/internal/store/storetest"
)

type client struct {
	t   *testing.T
	srv *httptest.Server
}

type resp struct {
	status int
	header http.Header
	body   map[string]any
}

func (c client) do(method, path, token string, body any) resp {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(c.t.Context(), method, c.srv.URL+path, rd)
	if err != nil {
		c.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.srv.Client().Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	out := resp{status: res.StatusCode, header: res.Header}
	raw, _ := io.ReadAll(res.Body)
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out.body)
	}
	return out
}

func (c client) want(r resp, status int, what string) resp {
	c.t.Helper()
	if r.status != status {
		c.t.Fatalf("%s: status %d, want %d (body %v)", what, r.status, status, r.body)
	}
	return r
}

func str(r resp, k string) string { s, _ := r.body[k].(string); return s }

func itemsOf(r resp) []map[string]any {
	xs, _ := r.body["items"].([]any)
	out := make([]map[string]any, len(xs))
	for i, x := range xs {
		out[i], _ = x.(map[string]any)
	}
	return out
}

// newServer serves the full API on st with cheap password hashing and two
// in-process workers.
func newServer(t *testing.T, st *store.Store) (client, *auth.Service) {
	t.Helper()
	return newServerWith(t, st, registry.New().Register(core.All()...).Register(codenode.New()).
		RegisterCredentialTypes(httpnode.CredentialTypes()...))
}

// newServerWith is newServer with a caller-built node registry; opts adjust
// the API dependencies (Events is run when set).
func newServerWith(t *testing.T, st *store.Store, reg *registry.Registry, opts ...func(*api.Deps)) (client, *auth.Service) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	master, err := crypto.ParseMasterKey("AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=")
	if err != nil {
		t.Fatal(err)
	}
	vault := credential.NewVault(st, master, reg)
	engine := runner.New(st, reg, vault)
	svc := auth.NewServiceWith(st, auth.Argon2Params{Memory: 1024, Time: 1, Threads: 1})
	deps := api.Deps{DB: st, Auth: svc, Store: st, Engine: engine, Vault: vault, Registry: reg}
	for _, o := range opts {
		o(&deps)
	}
	srv := httptest.NewServer(api.NewHandler(log, deps))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 3)
	if deps.Events != nil {
		go func() {
			deps.Events.Run(ctx, func(error) {})
			done <- struct{}{}
		}()
	}
	for i := range 2 {
		go func() {
			_ = runner.NewWorker(engine, runner.WorkerConfig{ID: fmt.Sprint("w", i), Lease: 3 * time.Second, PollInterval: 100 * time.Millisecond}, log).Run(ctx)
			done <- struct{}{}
		}()
	}
	t.Cleanup(func() {
		srv.Close()
		cancel()
		<-done
		<-done
		if deps.Events != nil {
			<-done
		}
	})
	return client{t: t, srv: srv}, svc
}

func TestAuthFlow(t *testing.T) {
	st := storetest.Setup(t)
	c, svc := newServer(t, st)
	ctx := context.Background()

	_, _, boot, err := svc.Bootstrap(ctx, "acme", "Acme", "Owner@Example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := svc.Bootstrap(ctx, "acme", "Acme", "x@example.com", time.Hour); err == nil {
		t.Fatal("bootstrap of an existing tenant must fail")
	}

	// Unauthenticated access.
	r := c.want(c.do("GET", "/v1/me", "", nil), 401, "no token")
	if r.header.Get("WWW-Authenticate") == "" || str(r, "code") != "unauthenticated" {
		t.Errorf("401 without challenge: %v %v", r.header, r.body)
	}
	c.want(c.do("GET", "/v1/me", "cct_garbage", nil), 401, "garbage token")
	c.want(c.do("GET", "/healthz", "", nil), 200, "public healthz")

	// Bootstrap token: owner without password sets one.
	me := c.want(c.do("GET", "/v1/me", boot, nil), 200, "me")
	if str(me, "email") != "owner@example.com" || str(me, "tenantRole") != "owner" || me.body["hasPassword"] != false {
		t.Fatalf("me %v", me.body)
	}
	c.want(c.do("PUT", "/v1/me/password", boot, map[string]any{"newPassword": "short"}), 400, "weak password")
	c.want(c.do("PUT", "/v1/me/password", boot, map[string]any{"newPassword": "owner-password-1"}), 204, "set password")
	c.want(c.do("PUT", "/v1/me/password", boot, map[string]any{"newPassword": "owner-password-2"}), 400, "current password now required")
	c.want(c.do("PUT", "/v1/me/password", boot, map[string]any{"newPassword": "x", "extra": 1}), 400, "unknown field")

	// Login.
	login := func(tenant, email, pw string) resp {
		return c.do("POST", "/v1/auth/login", "", map[string]any{"tenant": tenant, "email": email, "password": pw})
	}
	r = c.want(login("acme", "owner@example.com", "wrong-password!"), 401, "wrong password")
	wrongPw := str(r, "message")
	r = c.want(login("nope", "owner@example.com", "owner-password-1"), 401, "unknown tenant")
	if str(r, "message") != wrongPw {
		t.Error("login errors must not reveal which part was wrong")
	}
	c.want(login("acme", "ghost@example.com", "owner-password-1"), 401, "unknown user")
	r = c.want(login("acme", "OWNER@example.com", "owner-password-1"), 200, "login")
	owner := str(r, "token")
	if !strings.HasPrefix(owner, "ccs_") || r.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("session %q, headers %v", owner, r.header)
	}

	// Rate limit per tenant and email.
	for range 10 {
		login("acme", "limited@example.com", "wrong-password!")
	}
	c.want(login("acme", "limited@example.com", "wrong-password!"), 429, "rate limited")

	// Users.
	newUser := func(token, email, role string) resp {
		return c.do("POST", "/v1/users", token, map[string]any{"email": email, "tenantRole": role, "password": "user-password-1"})
	}
	admin := str(c.want(newUser(owner, "admin@example.com", "admin"), 201, "create admin"), "id")
	c.want(newUser(owner, "admin@example.com", "member"), 409, "duplicate email")
	c.want(newUser(owner, "not-an-email", "member"), 400, "bad email")
	adminTok := str(c.want(login("acme", "admin@example.com", "user-password-1"), 200, "admin login"), "token")
	c.want(newUser(adminTok, "owner2@example.com", "owner"), 403, "admin cannot create owners")
	alice := str(c.want(newUser(adminTok, "alice@example.com", "member"), 201, "create alice"), "id")
	bob := str(c.want(newUser(adminTok, "bob@example.com", "member"), 201, "create bob"), "id")
	aliceTok := str(c.want(login("acme", "alice@example.com", "user-password-1"), 200, "alice login"), "token")
	bobTok := str(c.want(login("acme", "bob@example.com", "user-password-1"), 200, "bob login"), "token")
	c.want(c.do("GET", "/v1/users", aliceTok, nil), 403, "members cannot list users")
	if n := len(itemsOf(c.want(c.do("GET", "/v1/users", adminTok, nil), 200, "list users"))); n != 4 {
		t.Errorf("users %d", n)
	}

	// Owner rules.
	ownerID := str(me, "id")
	c.want(c.do("PATCH", "/v1/users/"+ownerID, adminTok, map[string]any{"disabled": true}), 403, "admin cannot disable owner")
	c.want(c.do("PATCH", "/v1/users/"+ownerID, owner, map[string]any{"disabled": true}), 400, "no self-disable")
	c.want(c.do("PATCH", "/v1/users/"+ownerID, owner, map[string]any{"tenantRole": "admin"}), 400, "last owner stays")
	c.want(c.do("PATCH", "/v1/users/"+admin, adminTok, map[string]any{"displayName": "Ada"}), 200, "rename")

	// Projects and members.
	proj := c.want(c.do("POST", "/v1/projects", aliceTok, map[string]any{"name": "Billing"}), 201, "alice creates project")
	pid := str(proj, "id")
	if str(proj, "role") != "admin" {
		t.Errorf("creator role %v", proj.body)
	}
	c.want(c.do("POST", "/v1/projects", aliceTok, map[string]any{"name": "Billing"}), 409, "duplicate project")
	if ps := itemsOf(c.want(c.do("GET", "/v1/projects", bobTok, nil), 200, "bob projects")); len(ps) != 0 {
		t.Errorf("bob sees %v", ps)
	}
	if ps := itemsOf(c.want(c.do("GET", "/v1/projects", owner, nil), 200, "owner projects")); len(ps) != 1 {
		t.Errorf("owner sees %v", ps)
	}
	c.want(c.do("GET", "/v1/projects/"+pid+"/members", bobTok, nil), 404, "non-member gets 404")
	c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+bob, aliceTok, map[string]any{"role": "boss"}), 400, "bad role")
	c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+bob, aliceTok, map[string]any{"role": "viewer"}), 200, "add bob")
	if ms := itemsOf(c.want(c.do("GET", "/v1/projects/"+pid+"/members", bobTok, nil), 200, "viewer lists members")); len(ms) != 2 {
		t.Errorf("members %v", ms)
	}
	c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+bob, bobTok, map[string]any{"role": "admin"}), 403, "viewer cannot manage")
	c.want(c.do("PUT", "/v1/projects/"+pid+"/members/"+bob, adminTok, map[string]any{"role": "editor"}), 200, "tenant admin manages any project")
	c.want(c.do("DELETE", "/v1/projects/"+pid+"/members/"+bob, aliceTok, nil), 204, "remove bob")
	c.want(c.do("GET", "/v1/projects/"+pid+"/members", bobTok, nil), 404, "removed member")
	c.want(c.do("GET", "/v1/projects/not-a-uuid/members", aliceTok, nil), 404, "bad id")

	// Personal tokens.
	tok := c.want(c.do("POST", "/v1/me/tokens", aliceTok, map[string]any{"name": "ci"}), 201, "create token")
	pat := str(tok, "token")
	if !strings.HasPrefix(pat, "cct_") {
		t.Fatalf("token %v", tok.body)
	}
	c.want(c.do("GET", "/v1/me", pat, nil), 200, "use personal token")
	list := itemsOf(c.want(c.do("GET", "/v1/me/tokens", aliceTok, nil), 200, "list tokens"))
	if len(list) != 1 || list[0]["token"] != nil || list[0]["name"] != "ci" {
		t.Fatalf("tokens %v (secrets must not be listed)", list)
	}
	c.want(c.do("DELETE", "/v1/me/tokens/"+str(tok, "id"), bobTok, nil), 404, "other user's token")
	c.want(c.do("DELETE", "/v1/me/tokens/"+str(tok, "id"), aliceTok, nil), 204, "revoke")
	c.want(c.do("GET", "/v1/me", pat, nil), 401, "revoked token")
	c.want(c.do("POST", "/v1/me/tokens", aliceTok, map[string]any{"name": "old", "expiresAt": time.Now().Add(-time.Minute)}), 400, "past expiry")
	short := str(c.want(c.do("POST", "/v1/me/tokens", aliceTok, map[string]any{"name": "short", "expiresAt": time.Now().Add(2 * time.Second)}), 201, "short token"), "token")
	// Expiry is checked with the database clock, which may differ slightly
	// from the test's (Docker VMs drift): poll instead of sleeping exactly.
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		r := c.do("GET", "/v1/me", short, nil)
		if r.status == 401 {
			break
		}
		if r.status != 200 || time.Now().After(deadline) {
			t.Fatalf("expired token: status %d, want 401 within 10s", r.status)
		}
	}

	// Password change revokes other sessions, keeps the current one.
	aliceTok2 := str(c.want(login("acme", "alice@example.com", "user-password-1"), 200, "second session"), "token")
	c.want(c.do("PUT", "/v1/me/password", aliceTok, map[string]any{"currentPassword": "user-password-1", "newPassword": "user-password-2"}), 204, "change password")
	c.want(c.do("GET", "/v1/me", aliceTok, nil), 200, "current session survives")
	c.want(c.do("GET", "/v1/me", aliceTok2, nil), 401, "other session revoked")

	// Logout.
	c.want(c.do("POST", "/v1/auth/logout", aliceTok, nil), 204, "logout")
	c.want(c.do("GET", "/v1/me", aliceTok, nil), 401, "after logout")

	// Disabling blocks every token of the user.
	bobPat := str(c.want(c.do("POST", "/v1/me/tokens", bobTok, map[string]any{"name": "x"}), 201, "bob token"), "token")
	c.want(c.do("PATCH", "/v1/users/"+bob, adminTok, map[string]any{"disabled": true}), 200, "disable bob")
	c.want(c.do("GET", "/v1/me", bobTok, nil), 401, "disabled session")
	c.want(c.do("GET", "/v1/me", bobPat, nil), 401, "disabled personal token")
	c.want(login("acme", "bob@example.com", "user-password-1"), 401, "disabled login")
	c.want(c.do("PATCH", "/v1/users/"+bob, adminTok, map[string]any{"disabled": false}), 200, "enable bob")
	c.want(c.do("GET", "/v1/me", bobPat, nil), 200, "personal token works again")

	// Tenant isolation.
	_, _, other, err := svc.Bootstrap(ctx, "other", "Other", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c.want(c.do("GET", "/v1/projects/"+pid+"/members", other, nil), 404, "other tenant's project")
	c.want(c.do("PATCH", "/v1/users/"+alice, other, map[string]any{"displayName": "x"}), 404, "other tenant's user")
	if us := itemsOf(c.want(c.do("GET", "/v1/users", other, nil), 200, "other users")); len(us) != 1 {
		t.Errorf("other tenant sees %v", us)
	}
}

// raw returns the response body as text (to check exact numbers).
func (c client) raw(method, path, token string) string {
	c.t.Helper()
	req, err := http.NewRequestWithContext(c.t.Context(), method, c.srv.URL+path, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := c.srv.Client().Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return string(b)
}

// TestBootstrapWith covers the first-run path of cocon admin bootstrap: owner
// password and a first project in one step, and nothing created when the
// input is invalid.
func TestBootstrapWith(t *testing.T) {
	st := storetest.Setup(t)
	c, svc := newServer(t, st)
	ctx := context.Background()

	if _, err := svc.BootstrapWith(ctx, auth.BootstrapInput{Slug: "weak", Name: "Weak", Email: "o@weak.example",
		Password: "short", Project: "default", TokenTTL: time.Hour}); err == nil {
		t.Fatal("weak password accepted")
	}
	// The failed attempt created nothing: the slug is still free.
	r, err := svc.BootstrapWith(ctx, auth.BootstrapInput{Slug: "weak", Name: "Weak", Email: "o@weak.example",
		Password: "owner-password-1", Project: "  Platform  ", TokenTTL: time.Hour})
	if err != nil {
		t.Fatalf("bootstrap after a rejected attempt: %v", err)
	}
	if r.ProjectID == uuid.Nil || r.Token == "" {
		t.Fatalf("result %+v", r)
	}

	session := str(c.want(c.do("POST", "/v1/auth/login", "", map[string]any{
		"tenant": "weak", "email": "o@weak.example", "password": "owner-password-1"}), 200, "login with the bootstrap password"), "token")
	projects := c.want(c.do("GET", "/v1/projects", session, nil), 200, "projects")
	items, _ := projects.body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("projects %v", projects.body)
	}
	p := items[0].(map[string]any)
	if p["id"] != r.ProjectID.String() || p["name"] != "Platform" || p["role"] != "admin" {
		t.Fatalf("project %v, want Platform with the owner as admin", p)
	}
}
