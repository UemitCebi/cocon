package credential_test

import (
	"errors"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/credential"
	"cocon.xebi.io/internal/engine/registry"
	"cocon.xebi.io/internal/store/storetest"
)

func TestOAuthURLs(t *testing.T) {
	for _, raw := range []string{"http://example.org", "https://user:pass@example.org", "https://example.org/?state=a", "javascript:alert(1)", "https://example.org/#x"} {
		if _, err := credential.OAuthURL(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestOAuthBinding(t *testing.T) {
	ctx := t.Context()
	st := storetest.Setup(t)
	v := credential.NewVault(st, masterKey(t, 1), registry.New().RegisterCredentialTypes(credential.OAuthType()))
	tenant := storetest.Tenant(t, st, "grant")
	project := storetest.Project(t, st, tenant, "ops")
	data := map[string]any{"authorizationUrl": "https://id.example/authorize", "tokenUrl": "https://id.example/token", "resourceOrigin": "https://api.example", "clientId": "client", "clientSecret": "secret", "scope": "read"}
	meta, err := v.Create(ctx, tenant, project, "grant", credential.OAuthCode, data)
	if err != nil {
		t.Fatal(err)
	}
	c := credential.Connection{Tenant: tenant, ID: meta.ID, Session: uuid.New(), User: uuid.New(), Redirect: "https://cocon.example/v1/oauth2/callback"}
	start := func() string {
		target, err := v.Begin(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if q.Has("access_type") || q.Has("prompt") || q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 || q.Has("client_secret") || q.Has("code_verifier") {
			t.Fatal("unexpected authorization parameters")
		}
		return q.Get("state")
	}
	old := start()
	state := start()
	reject := func(attempt credential.Connection, s string) {
		err := v.Finish(ctx, attempt, s, "")
		if err == nil || err.Error() != "credential: invalid data: invalid or expired authorization, reconnect" {
			t.Fatalf("binding failed: %v", err)
		}
	}
	reject(c, old)
	other := c
	other.Session = uuid.New()
	reject(other, state)
	other = c
	other.User = uuid.New()
	reject(other, state)
	other = c
	other.Redirect = "https://elsewhere.example"
	reject(other, state)
	if err := v.Finish(ctx, c, state, ""); err == nil || err.Error() != "credential: invalid data: authorization declined" {
		t.Fatalf("denial: %v", err)
	}
	reject(c, state)
	state = start()
	if err := v.Update(ctx, tenant, meta.ID, data); err != nil {
		t.Fatal(err)
	}
	reject(c, state)
	data["refreshToken"] = "injected"
	if err := v.Update(ctx, tenant, meta.ID, data); !errors.Is(err, credential.ErrInvalidData) {
		t.Fatalf("accepted injected grant: %v", err)
	}
	wf := workflow(t, st, tenant, storetest.Project(t, st, tenant, "other"))
	if _, err := v.ForWorkflow(ctx, tenant, wf, meta.ID); !errors.Is(err, credential.ErrNotFound) {
		t.Fatalf("other project: %v", err)
	}
}

func TestGoogleAuthorizationRequest(t *testing.T) {
	ctx := t.Context()
	st := storetest.Setup(t)
	v := credential.NewVault(st, masterKey(t, 1), registry.New().RegisterCredentialTypes(credential.OAuthType()))
	tenant := storetest.Tenant(t, st, "google")
	project := storetest.Project(t, st, tenant, "ops")
	data := map[string]any{"authorizationUrl": "https://accounts.google.com/o/oauth2/v2/auth", "tokenUrl": "https://oauth2.googleapis.com/token", "resourceOrigin": "https://sheets.googleapis.com", "clientId": "client", "clientSecret": "secret", "scope": "https://www.googleapis.com/auth/spreadsheets.readonly"}
	meta, err := v.Create(ctx, tenant, project, "sheets", credential.OAuthCode, data)
	if err != nil {
		t.Fatal(err)
	}
	target, err := v.Begin(ctx, credential.Connection{Tenant: tenant, ID: meta.ID, Session: uuid.New(), User: uuid.New(), Redirect: "https://cocon.example/v1/oauth2/callback"})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("prompt") != "consent" || q.Get("access_type") != "offline" || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" || q.Has("client_secret") || q.Get("scope") != data["scope"] {
		t.Fatal("incorrect Google authorization request")
	}
}
