package httpnode_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cocon.xebi.io/internal/nodes/httpnode"
	"cocon.xebi.io/pkg/sdk"
	"cocon.xebi.io/pkg/sdk/sdktest"
)

// fakeOAuth2 is a token endpoint and an API that accepts only the newest
// token it issued.
type fakeOAuth2 struct {
	fetches   atomic.Int32
	mu        sync.Mutex
	current   string
	expiresIn any // sent as expires_in
	fail      int // token endpoint status, 0 for success
	gotForm   url.Values
	gotUser   string // Basic user and password after form-decoding
	gotPass   string
	delay     time.Duration
	srv       *httptest.Server
}

func newFakeOAuth2(t *testing.T) *fakeOAuth2 {
	f := &fakeOAuth2{expiresIn: 3600}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			time.Sleep(f.delay)
			n := f.fetches.Add(1)
			_ = r.ParseForm()
			f.gotForm = r.PostForm
			if u, p, ok := r.BasicAuth(); ok {
				f.gotUser, _ = url.QueryUnescape(u)
				f.gotPass, _ = url.QueryUnescape(p)
			}
			if f.fail != 0 {
				w.WriteHeader(f.fail)
				_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"bad client"}`))
				return
			}
			f.current = fmt.Sprintf("tok-%d", n)
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": f.current, "token_type": "Bearer", "expires_in": f.expiresIn})
		case "/api":
			if r.Header.Get("Authorization") != "Bearer "+f.current {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"message":"bad token"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOAuth2) revoke() { f.mu.Lock(); f.current = "revoked"; f.mu.Unlock() }

func oauthCred(f *fakeOAuth2, extra map[string]any) sdk.Credential {
	data := map[string]any{"tokenUrl": f.srv.URL + "/token", "clientId": "my client", "clientSecret": "s3:cr/t&x"}
	for k, v := range extra {
		data[k] = v
	}
	return sdk.NewCredential("c1", "oauth2ClientCredentials", data)
}

func runWith(node *httpnode.Request, url string, cred sdk.Credential) (*sdktest.Output, error) {
	in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{})}, Params: obj{"url": url},
		Info: sdk.ExecutionInfo{ExecutionID: "e1", NodeID: "h"}, Credentials: map[string]sdk.Credential{"auth": cred}}
	return sdktest.Run(context.Background(), node, in)
}

func TestOAuth2ClientCredentials(t *testing.T) {
	t.Run("token is fetched once, cached and sent", func(t *testing.T) {
		f := newFakeOAuth2(t)
		node := httpnode.New(loopbackClient())
		cred := oauthCred(f, map[string]any{"scope": "read write", "audience": "https://api.example"})
		for range 3 {
			if _, err := runWith(node, f.srv.URL+"/api", cred); err != nil {
				t.Fatal(err)
			}
		}
		if n := f.fetches.Load(); n != 1 {
			t.Errorf("%d token fetches, want 1", n)
		}
		if f.gotUser != "my client" || f.gotPass != "s3:cr/t&x" {
			t.Errorf("basic auth %q %q", f.gotUser, f.gotPass)
		}
		if f.gotForm.Get("grant_type") != "client_credentials" || f.gotForm.Get("scope") != "read write" ||
			f.gotForm.Get("audience") != "https://api.example" || f.gotForm.Get("client_secret") != "" {
			t.Errorf("form %v", f.gotForm)
		}
		// An edited credential (rotated secret) gets its own token.
		if _, err := runWith(node, f.srv.URL+"/api", oauthCred(f, map[string]any{"clientSecret": "new"})); err != nil {
			t.Fatal(err)
		}
		if n := f.fetches.Load(); n != 2 {
			t.Errorf("%d token fetches after rotation, want 2", n)
		}
	})

	t.Run("client secret in the body", func(t *testing.T) {
		f := newFakeOAuth2(t)
		if _, err := runWith(httpnode.New(loopbackClient()), f.srv.URL+"/api", oauthCred(f, map[string]any{"clientAuth": "body"})); err != nil {
			t.Fatal(err)
		}
		if f.gotForm.Get("client_id") != "my client" || f.gotForm.Get("client_secret") != "s3:cr/t&x" || f.gotUser != "" {
			t.Errorf("form %v, basic user %q", f.gotForm, f.gotUser)
		}
	})

	t.Run("a rejected token is dropped and the error is retryable", func(t *testing.T) {
		f := newFakeOAuth2(t)
		node := httpnode.New(loopbackClient())
		cred := oauthCred(f, nil)
		if _, err := runWith(node, f.srv.URL+"/api", cred); err != nil {
			t.Fatal(err)
		}
		f.revoke()
		_, err := runWith(node, f.srv.URL+"/api", cred)
		if err == nil || !sdk.IsRetryable(err) || !strings.Contains(err.Error(), "401") {
			t.Fatalf("after revoke: %v", err)
		}
		if _, err := runWith(node, f.srv.URL+"/api", cred); err != nil {
			t.Fatalf("retry: %v", err)
		}
		if n := f.fetches.Load(); n != 2 {
			t.Errorf("%d token fetches, want 2", n)
		}
	})

	t.Run("short-lived tokens are renewed", func(t *testing.T) {
		f := newFakeOAuth2(t)
		f.expiresIn = "2" // a string, as some servers send it; renewed after 1s
		node := httpnode.New(loopbackClient())
		cred := oauthCred(f, nil)
		if _, err := runWith(node, f.srv.URL+"/api", cred); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond)
		if _, err := runWith(node, f.srv.URL+"/api", cred); err != nil {
			t.Fatal(err)
		}
		if n := f.fetches.Load(); n != 2 {
			t.Errorf("%d token fetches, want 2", n)
		}
	})

	t.Run("concurrent runs share one fetch", func(t *testing.T) {
		f := newFakeOAuth2(t)
		f.delay = 100 * time.Millisecond
		node := httpnode.New(loopbackClient())
		cred := oauthCred(f, nil)
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for range 8 {
			wg.Go(func() {
				if _, err := runWith(node, f.srv.URL+"/api", cred); err != nil {
					errs <- err
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
		if n := f.fetches.Load(); n != 1 {
			t.Errorf("%d token fetches, want 1", n)
		}
	})

	t.Run("token endpoint errors", func(t *testing.T) {
		f := newFakeOAuth2(t)
		f.fail = http.StatusUnauthorized
		_, err := runWith(httpnode.New(loopbackClient()), f.srv.URL+"/api", oauthCred(f, nil))
		if err == nil || sdk.IsRetryable(err) || !strings.Contains(err.Error(), "invalid_client: bad client") || strings.Contains(err.Error(), "s3:cr") {
			t.Errorf("401: %v", err)
		}
		f.fail = http.StatusServiceUnavailable
		if _, err := runWith(httpnode.New(loopbackClient()), f.srv.URL+"/api", oauthCred(f, nil)); err == nil || !sdk.IsRetryable(err) {
			t.Errorf("503: %v", err)
		}
		for _, u := range []string{"http://auth.example.com/token", "ftp://x/token", "/token"} {
			cred := oauthCred(f, map[string]any{"tokenUrl": u})
			if _, err := runWith(httpnode.New(loopbackClient()), f.srv.URL+"/api", cred); err == nil || sdk.IsRetryable(err) || !strings.Contains(err.Error(), "https") {
				t.Errorf("%s: %v", u, err)
			}
		}
		cred := oauthCred(f, map[string]any{"clientAuth": "jwt"})
		if _, err := runWith(httpnode.New(loopbackClient()), f.srv.URL+"/api", cred); err == nil || !strings.Contains(err.Error(), "basic or body") {
			t.Errorf("clientAuth: %v", err)
		}
	})

	t.Run("pagination authorizes every page", func(t *testing.T) {
		f := newFakeOAuth2(t)
		pages := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			ok := r.Header.Get("Authorization") == "Bearer "+f.current
			f.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("page") == "" {
				w.Header().Set("Link", `<`+"http://"+r.Host+`/items?page=2>; rel="next"`)
				_, _ = w.Write([]byte(`[{"n":1}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"n":2}]`))
		}))
		defer pages.Close()
		in := &sdktest.Input{Ports: map[string][]sdk.Item{"main": sdktest.Items(obj{})},
			Params: obj{"url": pages.URL + "/items", "pagination": obj{"mode": "linkHeader"}},
			Info:   sdk.ExecutionInfo{ExecutionID: "e1", NodeID: "h"}, Credentials: map[string]sdk.Credential{"auth": oauthCred(f, nil)}}
		out, err := sdktest.Run(context.Background(), httpnode.New(loopbackClient()), in)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(out.Ports["main"]); n != 2 || f.fetches.Load() != 1 {
			t.Errorf("%d records, %d fetches", n, f.fetches.Load())
		}
	})
}

func TestDelegatedOrigin(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer delegated-secret" {
			t.Error("wrong bearer")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/other", http.StatusFound)
			return
		}
		fmt.Fprint(w, "delegated-secret")
	}))
	defer server.Close()
	node := httpnode.New(loopbackClient())
	cred := sdk.NewCredential("credential", "oauth2AuthorizationCode", map[string]any{"resourceOrigin": server.URL, "accessToken": "delegated-secret"})
	for _, target := range []string{"https://example.org", server.URL + "/redirect", server.URL + "/echo"} {
		if _, err := runWith(node, target, cred); err == nil || strings.Contains(err.Error(), "delegated-secret") {
			t.Errorf("unexpected result for %s", target)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("expected two same-origin requests, got %d", calls.Load())
	}
}
