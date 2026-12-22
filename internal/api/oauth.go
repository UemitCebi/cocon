package api

import (
	"encoding/base64"
	"net/http"
	"strings"

	"cocon.xebi.io/internal/auth"
	"cocon.xebi.io/internal/credential"
)

const oauthCookie = "cocon_oauth_handoff"

func (h *handlers) handoff(w http.ResponseWriter, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: oauthCookie, Value: value, Path: "/v1/oauth2/", MaxAge: seconds, HttpOnly: true, Secure: strings.HasPrefix(h.webhooks.PublicURL, "https://"), SameSite: http.SameSiteLaxMode})
}

// The callback has no bearer session. It cannot grant access. Only the
// authenticated finish request in the originating tab may redeem the code.
func (h *handlers) oauthCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	q := r.URL.Query()
	state, code := q.Get("state"), q.Get("code")
	if len(q["state"]) != 1 || len(state) != 43 || len(q["code"]) > 1 || len(code) > 2700 {
		writeJSON(w, 400, apiError{Code: "invalid", Message: "Invalid authorization response"})
		return
	}
	if q.Has("error") {
		code = ""
	}
	h.handoff(w, base64.RawURLEncoding.EncodeToString([]byte(state+code)), 300)
	http.Redirect(w, r, "/ui/#/oauth2", http.StatusSeeOther)
}

func (h *handlers) oauth(w http.ResponseWriter, r *http.Request, p auth.Principal) {
	w.Header().Set("Cache-Control", "no-store")
	if p.TokenKind != auth.KindSession {
		writeJSON(w, 403, apiError{Code: "forbidden", Message: "Sign in to connect a credential"})
		return
	}
	m, err := h.credentialFor(r, p, auth.CredentialWrite)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if m.Type != credential.OAuthCode {
		h.fail(w, r, &badRequest{msg: "Expected an OAuth2 authorization code credential"})
		return
	}
	redirect := strings.TrimRight(h.webhooks.PublicURL, "/") + "/v1/oauth2/callback"
	if _, err := credential.OAuthURL(redirect); err != nil {
		h.fail(w, r, err)
		return
	}
	c := credential.Connection{Tenant: p.TenantID, ID: m.ID, Session: p.TokenID, User: p.UserID, Redirect: redirect}
	var data any
	switch r.Pattern {
	case "POST /v1/oauth2/{id}/start":
		var target string
		target, err = h.vault.Begin(r.Context(), c)
		data = map[string]string{"authorizationUrl": target}
	case "POST /v1/oauth2/{id}/finish":
		cookie, e := r.Cookie(oauthCookie)
		h.handoff(w, "", -1)
		if e != nil {
			h.fail(w, r, &badRequest{msg: "Missing authorization response. Connect again."})
			return
		}
		raw, e := base64.RawURLEncoding.DecodeString(cookie.Value)
		if e != nil || len(raw) < 43 {
			h.fail(w, r, &badRequest{msg: "Invalid authorization response"})
			return
		}
		err = h.vault.Finish(r.Context(), c, string(raw[:43]), string(raw[43:]))
		data = map[string]bool{"connected": true}
	default:
		var connected bool
		connected, err = h.vault.Connected(r.Context(), c)
		data = map[string]any{"connected": connected, "redirectUrl": redirect}
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, 200, data)
}
