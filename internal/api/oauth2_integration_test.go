package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/nodes/core"
	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/internal/store/storetest"
)

// TestOAuth2ClientCredentials is the 4d reference for OAuth2 (ADR 0034): a
// person creates the credential, a published workflow calls an API behind
// the client credentials grant; the token is fetched once for several runs,
// a revoked token is replaced by the node's retry, and neither the token nor
// the secret shows up in what the API returns.
func TestOAuth2ClientCredentials(t *testing.T) {
	st, _ := storetest.SetupURL(t)
	ctx := context.Background()

	var fetches atomic.Int32
	var mu sync.Mutex
	current := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth/token":
			id, secret, _ := r.BasicAuth()
			if id != "sync-client" || secret != "very-secret" || r.FormValue("grant_type") != "client_credentials" || r.FormValue("scope") != "orders.read" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
				return
			}
			current = fmt.Sprintf("access-%d", fetches.Add(1))
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": current, "token_type": "bearer", "expires_in": 3600})
		case "/orders":
			if r.Header.Get("Authorization") != "Bearer "+current {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`[{"id":1},{"id":2}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	loopback := netguard.Policy{Allowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}}
	reg := registry.New().Register(core.All()...).
		Register(httpnode.New(netguard.NewClient(loopback, netguard.Options{}))).
		RegisterCredentialTypes(httpnode.CredentialTypes()...)
	c, svc := newServerWith(t, st, reg)
	_, _, owner, err := svc.Bootstrap(ctx, "acme", "Acme", "owner@example.com", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pid := str(c.want(c.do("POST", "/v1/projects", owner, map[string]any{"name": "Shop"}), 201, "project"), "id")

	// The person's part: the type is known and validated, the secret is never shown again.
	c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "shop api", "type": "oauth2ClientCredentials",
		"data": map[string]any{"tokenUrl": srv.URL + "/oauth/token", "clientId": "sync-client"}}), 400, "missing secret")
	cred := c.want(c.do("POST", "/v1/projects/"+pid+"/credentials", owner, map[string]any{"name": "shop api", "type": "oauth2ClientCredentials",
		"data": map[string]any{"tokenUrl": srv.URL + "/oauth/token", "clientId": "sync-client", "clientSecret": "very-secret", "scope": "orders.read"}}), 201, "credential")
	if strings.Contains(fmtJSON(cred.body), "very-secret") {
		t.Errorf("credential response shows the secret: %s", fmtJSON(cred.body))
	}

	wf := c.want(c.do("POST", "/v1/projects/"+pid+"/workflows", owner, map[string]any{"definition": def(t, `{"schemaVersion":2,"name":"orders","nodes":[
	 {"id":"t","name":"Start","type":"core.manualTrigger@1","settings":{}},
	 {"id":"fetch","name":"Orders","type":"http.request@1","params":{"url":"`+srv.URL+`/orders"},
	  "credentials":{"auth":{"id":"`+str(cred, "id")+`"}},"settings":{"retry":{"maxAttempts":2,"backoff":"fixed","initialDelay":"10ms"}}}],
	 "connections":[{"from":"t","fromPort":"main","to":"fetch","toPort":"main"}]}`)}), 201, "workflow")
	wid := str(wf, "id")
	c.want(c.do("POST", "/v1/workflows/"+wid+"/publish", owner, map[string]any{"message": "v1"}), 201, "publish")

	run := func(name string) string {
		t.Helper()
		start := c.want(c.do("POST", "/v1/workflows/"+wid+"/executions", owner, map[string]any{}), 202, name)
		eid := str(start, "executionId")
		if ex := c.waitExecution(owner, eid); str(ex, "status") != "succeeded" {
			t.Fatalf("%s: %s", name, fmtJSON(ex.body))
		}
		nr := c.want(c.do("GET", "/v1/executions/"+eid+"/node-runs/fetch", owner, nil), 200, name+" fetch")
		if out := fmtJSON(nr.body); strings.Contains(out, "access-") || strings.Contains(out, "very-secret") {
			t.Errorf("%s: token or secret in the node run: %s", name, out)
		}
		return fmt.Sprint(nr.body["attempt"])
	}
	run("run 1")
	run("run 2")
	if n := fetches.Load(); n != 1 {
		t.Errorf("%d token fetches for two runs, want 1", n)
	}

	// The provider revokes the token: the first attempt gets 401, the retry a new token.
	mu.Lock()
	current = "revoked"
	mu.Unlock()
	if attempt := run("run 3"); attempt != "2" {
		t.Errorf("run 3 attempt %s, want 2", attempt)
	}
	if n := fetches.Load(); n != 2 {
		t.Errorf("%d token fetches, want 2", n)
	}
}
