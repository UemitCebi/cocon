package httpnode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"cocon.xebi.io/internal/netguard"
	"cocon.xebi.io/pkg/sdk"
)

// OAuth2 client credentials (RFC 6749 §4.4): the node fetches an access
// token from the credential's token URL, caches it per process until shortly
// before it expires, and sends it as a bearer token.
const (
	oauth2Type       = "oauth2ClientCredentials"
	tokenSkew        = 30 * time.Second // renew this long before expiry
	tokenDefaultLife = 5 * time.Minute  // when the server sends no expires_in
	tokenTimeout     = 30 * time.Second
	tokenMaxBytes    = 64 << 10
)

func oauth2CredentialType() sdk.CredentialType {
	return sdk.CredentialType{Type: oauth2Type, DisplayName: "OAuth2 Client Credentials", Fields: []sdk.CredentialField{
		{Name: "tokenUrl", DisplayName: "Token URL (https)", Required: true},
		{Name: "clientId", DisplayName: "Client ID", Required: true},
		{Name: "clientSecret", DisplayName: "Client secret", Secret: true, Required: true},
		{Name: "scope", DisplayName: "Scope (space-separated, optional)"},
		{Name: "audience", DisplayName: "Audience (optional, e.g. Auth0)"},
		{Name: "clientAuth", DisplayName: "Client authentication: basic (default) or body"},
	}}
}

type cachedToken struct {
	value   string
	renewAt time.Time
}

// tokens caches access tokens by credential ID and a hash of its fields, so
// an edited credential (a rotated secret) never reuses an old token.
type tokens struct {
	mu    sync.Mutex
	cache map[string]cachedToken
	group singleflight.Group
	now   func() time.Time
}

func newTokens() *tokens {
	return &tokens{cache: map[string]cachedToken{}, now: time.Now}
}

func tokenKey(c sdk.Credential) string {
	h := sha256.New()
	for _, f := range []string{"tokenUrl", "clientId", "clientSecret", "scope", "audience", "clientAuth"} {
		h.Write([]byte(c.String(f)))
		h.Write([]byte{0})
	}
	return c.ID + ":" + hex.EncodeToString(h.Sum(nil))
}

// get returns a valid access token, fetching one if needed; concurrent
// callers share one fetch.
func (t *tokens) get(ctx context.Context, client *http.Client, c sdk.Credential) (string, error) {
	key := tokenKey(c)
	t.mu.Lock()
	if tok, ok := t.cache[key]; ok && t.now().Before(tok.renewAt) {
		t.mu.Unlock()
		return tok.value, nil
	}
	t.mu.Unlock()
	v, err, _ := t.group.Do(key, func() (any, error) {
		tok, err := fetchToken(ctx, client, c, t.now)
		if err != nil {
			return "", err
		}
		t.mu.Lock()
		t.cache[key] = tok
		t.mu.Unlock()
		return tok.value, nil
	})
	if err != nil {
		return "", err
	}
	return v.(string), nil
}

// drop forgets the credential's token (the API answered 401).
func (t *tokens) drop(c sdk.Credential) {
	t.mu.Lock()
	delete(t.cache, tokenKey(c))
	t.mu.Unlock()
}

func fetchToken(ctx context.Context, client *http.Client, c sdk.Credential, now func() time.Time) (cachedToken, error) {
	u, err := url.Parse(strings.TrimSpace(c.String("tokenUrl")))
	secure := err == nil && (u.Scheme == "https" || (u.Scheme == "http" && isLoopback(u.Hostname())))
	if !secure || u.Host == "" {
		return cachedToken{}, sdk.Permanent(errors.New("oauth2: tokenUrl must be an absolute https URL"))
	}
	form := url.Values{"grant_type": {"client_credentials"}}
	if s := c.String("scope"); s != "" {
		form.Set("scope", s)
	}
	if a := c.String("audience"); a != "" {
		form.Set("audience", a)
	}
	id, secret := c.String("clientId"), c.String("clientSecret")
	style := strings.ToLower(cmpOr(c.String("clientAuth"), "basic"))
	switch style {
	case "basic":
	case "body":
		form.Set("client_id", id)
		form.Set("client_secret", secret)
	default:
		return cachedToken{}, sdk.Permanent(fmt.Errorf("oauth2: clientAuth must be basic or body, got %q", style))
	}
	ctx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return cachedToken{}, sdk.Permanent(fmt.Errorf("oauth2: %w", err))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if style == "basic" {
		// RFC 6749 §2.3.1: form-encode both parts before Basic encoding.
		req.SetBasicAuth(url.QueryEscape(id), url.QueryEscape(secret))
	}
	started := now()
	resp, err := client.Do(req)
	if err != nil {
		if netguard.IsBlocked(err) {
			return cachedToken{}, sdk.Permanent(fmt.Errorf("oauth2 token request: %w", err))
		}
		return cachedToken{}, sdk.Retryable(errors.New("oauth2 token request: " + redactURL(err.Error(), u)))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, tokenMaxBytes))
	if err != nil {
		return cachedToken{}, sdk.Retryable(fmt.Errorf("oauth2 token response: %w", err))
	}
	var body struct {
		AccessToken string          `json:"access_token"`
		TokenType   string          `json:"token_type"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
		Error       string          `json:"error"`
		Description string          `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &body)
	if resp.StatusCode >= 400 {
		msg := fmt.Sprintf("oauth2 token endpoint: HTTP %s", resp.Status)
		if body.Error != "" {
			msg += ": " + body.Error
			if body.Description != "" {
				msg += ": " + truncate(body.Description, 200)
			}
		}
		if resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500 {
			return cachedToken{}, sdk.Retryable(errors.New(msg))
		}
		return cachedToken{}, sdk.Permanent(errors.New(msg))
	}
	if body.AccessToken == "" {
		return cachedToken{}, sdk.Permanent(errors.New("oauth2 token endpoint: the response has no access_token"))
	}
	if body.TokenType != "" && !strings.EqualFold(body.TokenType, "bearer") {
		return cachedToken{}, sdk.Permanent(fmt.Errorf("oauth2 token endpoint: token_type %q is not supported (bearer only)", body.TokenType))
	}
	life := tokenDefaultLife
	if s := strings.Trim(string(body.ExpiresIn), `"`); s != "" && s != "null" {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			life = time.Duration(n) * time.Second
		}
	}
	renew := life - tokenSkew
	if renew < life/2 {
		renew = life / 2
	}
	return cachedToken{value: body.AccessToken, renewAt: started.Add(renew)}, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
