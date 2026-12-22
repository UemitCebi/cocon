package credential

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"cocon.xebi.io/pkg/sdk"
)

// ApplyGrant binds a vault-resolved bearer token to its resource origin.
func ApplyGrant(req *http.Request, c sdk.Credential) error {
	origin := req.URL.Scheme + "://" + req.URL.Host
	if req.URL.User != nil || !strings.EqualFold(origin, strings.TrimSuffix(c.String("resourceOrigin"), "/")) || req.Host != req.URL.Host {
		return sdk.Permanent(errors.New("OAuth2 resource origin mismatch"))
	}
	if c.String("accessToken") == "" {
		return sdk.Permanent(errors.New("missing OAuth2 access token"))
	}
	req.Header.Set("Authorization", "Bearer "+c.String("accessToken"))
	return nil
}

// WithoutRedirects keeps the injected transport and leaves redirect handling to the caller.
func WithoutRedirects(client *http.Client) *http.Client {
	guarded := *client
	guarded.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &guarded
}

// CheckGrantResponse rejects reflected secrets before mapping outputs or provider errors.
func CheckGrantResponse(resp *http.Response, raw []byte, token string) error {
	if bytes.Contains(raw, []byte(token)) || strings.Contains(fmt.Sprint(resp.Header), token) || strings.Contains(resp.Status, token) {
		return sdk.Permanent(errors.New("OAuth2 resource returned a protected token"))
	}
	return nil
}
