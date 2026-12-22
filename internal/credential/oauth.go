package credential

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"cocon.xebi.io/internal/crypto"
	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/internal/store/sqlcgen"
	"cocon.xebi.io/pkg/sdk"
)

// OAuthCode is the delegated grant in ADR 0053. Only the configuration
// fields are editable. Transaction and token fields live in the same envelope.
const OAuthCode = "oauth2AuthorizationCode"

func OAuthType() sdk.CredentialType {
	return sdk.CredentialType{Type: OAuthCode, DisplayName: "OAuth2 authorization code", Fields: []sdk.CredentialField{
		{Name: "authorizationUrl", DisplayName: "Authorization URL", Required: true},
		{Name: "tokenUrl", DisplayName: "Token URL", Required: true},
		{Name: "clientId", DisplayName: "Client ID", Required: true},
		{Name: "clientSecret", DisplayName: "Client secret", Required: true, Secret: true},
		{Name: "scope", DisplayName: "Scopes (space-separated)", Required: true},
		{Name: "resourceOrigin", DisplayName: "Resource origin (https://graph.microsoft.com)", Required: true},
	}}
}

// OAuthURL admits plain HTTP only for local development. Provider URLs
// must not smuggle a second set of OAuth parameters into the request.
func OAuthURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err == nil && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && !u.ForceQuery && !strings.Contains(raw, "\\") {
		if u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()) {
			return u, nil
		}
	}
	return nil, fmt.Errorf("%w: expected an HTTPS URL without user information, query or fragment", ErrInvalidData)
}

// ADR 0056 allows only this exact cross-origin pair and these resource origins.
func (g grant) googleWorkspace() bool {
	if g.field("authorizationUrl") != "https://accounts.google.com/o/oauth2/v2/auth" ||
		g.field("tokenUrl") != "https://oauth2.googleapis.com/token" {
		return false
	}
	switch g.field("resourceOrigin") {
	case "https://sheets.googleapis.com", "https://www.googleapis.com", "https://gmail.googleapis.com":
		return true
	}
	return false
}

func validateCode(data map[string]any) error {
	for _, field := range OAuthType().Fields {
		if s, ok := data[field.Name].(string); !ok || strings.TrimSpace(s) == "" {
			return fmt.Errorf("%w: missing %s", ErrInvalidData, field.Name)
		}
	}
	a, err := OAuthURL(data["authorizationUrl"].(string))
	if err != nil {
		return err
	}
	t, err := OAuthURL(data["tokenUrl"].(string))
	if err != nil {
		return err
	}
	if (a.Scheme != t.Scheme || a.Host != t.Host) && !grant(data).googleWorkspace() {
		return fmt.Errorf("%w: provider endpoints must share an origin", ErrInvalidData)
	}
	r, err := OAuthURL(data["resourceOrigin"].(string))
	if err != nil {
		return err
	}
	if r.Path != "" && r.Path != "/" {
		return fmt.Errorf("%w: resource origin cannot contain a path", ErrInvalidData)
	}
	return nil
}

// WithOAuthPolicy applies the installation's network guard to grants.
func (v *Vault) WithOAuthPolicy(p netguard.Policy) *Vault {
	v.oauth = netguard.NewClient(p, netguard.Options{})
	v.oauth.Timeout = 10 * time.Second
	v.oauth.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return v
}

type grant map[string]any

func (g grant) field(k string) string { s, _ := g[k].(string); return s }
func (g grant) valid(k string) bool {
	t, err := time.Parse(time.RFC3339Nano, g.field(k))
	return err == nil && time.Now().Before(t)
}
func (g grant) connected() bool { return g.field("refreshToken") != "" || g.valid("expires") }

// lockedGrant serializes callback consumption and refresh across replicas.
// A rejected exchange must still commit consumption of the pending state.
func (v *Vault) lockedGrant(ctx context.Context, tenant, id uuid.UUID, fn func(grant) (bool, error)) error {
	if v.master == nil {
		return ErrNoMasterKey
	}
	var outcome error
	err := v.st.InTenant(ctx, tenant, func(q *sqlcgen.Queries) error {
		c, err := q.LockOAuthCredential(ctx, id)
		if err != nil {
			return mapErr(err)
		}
		key, err := v.openTenantKey(ctx, q, tenant, c.TenantKeyID)
		if err != nil {
			return err
		}
		pt, err := crypto.OpenData(key, crypto.Sealed{Ciphertext: c.Ciphertext, WrappedKey: c.WrappedKey}, aad(tenant, id, c.Type))
		if err != nil {
			return err
		}
		var g grant
		if err := sdk.DecodeJSON(pt, &g); err != nil {
			return err
		}
		save, result := fn(g)
		outcome = result
		if !save {
			return nil
		}
		sealed, err := seal(key, tenant, id, c.Type, g)
		if err != nil {
			return err
		}
		_, err = q.UpdateCredentialData(ctx, sqlcgen.UpdateCredentialDataParams{ID: id, TenantKeyID: c.TenantKeyID, Ciphertext: sealed.Ciphertext, WrappedKey: sealed.WrappedKey})
		return err
	})
	if err != nil {
		return err
	}
	return outcome
}

// Connection describes an authenticated browser's authorization attempt.
type Connection struct {
	Tenant, ID, User, Session uuid.UUID
	Redirect                  string
}

func (v *Vault) Connected(ctx context.Context, c Connection) (bool, error) {
	var connected bool
	err := v.lockedGrant(ctx, c.Tenant, c.ID, func(g grant) (bool, error) { connected = g.connected(); return false, nil })
	return connected, err
}

func randomValue() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (v *Vault) Begin(ctx context.Context, c Connection) (string, error) {
	var target string
	err := v.lockedGrant(ctx, c.Tenant, c.ID, func(g grant) (bool, error) {
		state, verifier := randomValue(), randomValue()
		g["state"], g["verifier"], g["until"] = state, verifier, time.Now().Add(5*time.Minute).Format(time.RFC3339Nano)
		g["user"], g["session"], g["redirect"] = c.User.String(), c.Session.String(), c.Redirect
		sum := sha256.Sum256([]byte(verifier))
		q := url.Values{
			"client_id": {g.field("clientId")}, "response_type": {"code"}, "scope": {g.field("scope")}, "redirect_uri": {c.Redirect}, "state": {state},
			"code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
		}
		if g.googleWorkspace() {
			q.Set("access_type", "offline")
			q.Set("prompt", "consent")
		}
		target = g.field("authorizationUrl") + "?" + q.Encode()
		return true, nil
	})
	return target, err
}

func (v *Vault) Finish(ctx context.Context, c Connection, state, code string) error {
	return v.lockedGrant(ctx, c.Tenant, c.ID, func(g grant) (bool, error) {
		if state == "" || g.field("state") != state || !g.valid("until") || g.field("session") != c.Session.String() || g.field("user") != c.User.String() || g.field("redirect") != c.Redirect {
			return false, fmt.Errorf("%w: invalid or expired authorization, reconnect", ErrInvalidData)
		}
		verifier := g.field("verifier")
		for _, k := range []string{"state", "verifier", "until", "user", "session", "redirect"} {
			delete(g, k)
		}
		if code == "" {
			return true, fmt.Errorf("%w: authorization declined", ErrInvalidData)
		}
		form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier}, "redirect_uri": {c.Redirect}}
		if err := v.exchange(ctx, g, form); err != nil {
			return true, fmt.Errorf("%w: authorization exchange failed, reconnect", ErrInvalidData)
		}
		return true, nil
	})
}

var errReconnect = errors.New("OAuth2 authorization required: reconnect the credential")
var errProvider = errors.New("OAuth2 token service unavailable")

func (v *Vault) exchange(ctx context.Context, g grant, form url.Values) error {
	form.Set("client_id", g.field("clientId"))
	form.Set("client_secret", g.field("clientSecret"))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.field("tokenUrl"), strings.NewReader(form.Encode()))
	if err != nil {
		return errProvider
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := v.oauth.Do(req)
	if err != nil {
		return errProvider
	}
	defer func() { _ = res.Body.Close() }()
	var tok struct {
		Access   string `json:"access_token"`
		Refresh  string `json:"refresh_token"`
		Type     string `json:"token_type"`
		Lifetime int64  `json:"expires_in"`
		Error    string `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&tok) != nil {
		return errProvider
	}
	if tok.Error == "invalid_grant" {
		return errReconnect
	}
	if res.StatusCode != 200 || tok.Error != "" || !strings.EqualFold(tok.Type, "bearer") || len(tok.Access) < 4 || strings.ContainsAny(tok.Access, "\r\n") || tok.Lifetime < 1 || tok.Lifetime > 31536000 {
		return errProvider
	}
	if tok.Refresh != "" || form.Get("grant_type") == "authorization_code" {
		g["refreshToken"] = tok.Refresh
	}
	lifetime := time.Duration(tok.Lifetime) * time.Second
	g["accessToken"] = tok.Access
	g["expires"] = time.Now().Add(lifetime - min(lifetime/2, 30*time.Second)).Format(time.RFC3339Nano)
	return nil
}

func (v *Vault) resolveCode(ctx context.Context, tenant, id uuid.UUID) (Resolved, error) {
	var out Resolved
	err := v.lockedGrant(ctx, tenant, id, func(g grant) (bool, error) {
		refresh := !g.valid("expires")
		if refresh {
			if g.field("refreshToken") == "" {
				return false, errReconnect
			}
			err := v.exchange(ctx, g, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {g.field("refreshToken")}})
			if errors.Is(err, errReconnect) {
				delete(g, "accessToken")
				delete(g, "refreshToken")
				delete(g, "expires")
				return true, err
			}
			if err != nil {
				return false, err
			}
		}
		out.Credential = sdk.NewCredential(id.String(), OAuthCode, map[string]any{"resourceOrigin": g.field("resourceOrigin"), "accessToken": g.field("accessToken")})
		out.Secrets = []string{g.field("accessToken"), g.field("clientSecret")}
		if g.field("refreshToken") != "" {
			out.Secrets = append(out.Secrets, g.field("refreshToken"))
		}
		return refresh, nil
	})
	return out, err
}
