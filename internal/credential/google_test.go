package credential

import (
	"maps"
	"testing"
)

func TestGoogleWorkspaceBoundary(t *testing.T) {
	g := grant{
		"authorizationUrl": "https://accounts.google.com/o/oauth2/v2/auth",
		"tokenUrl":         "https://oauth2.googleapis.com/token",
		"resourceOrigin":   "https://sheets.googleapis.com",
		"clientId":         "client", "clientSecret": "secret", "scope": "https://www.googleapis.com/auth/spreadsheets.readonly",
	}
	for _, origin := range []string{"https://sheets.googleapis.com", "https://www.googleapis.com", "https://gmail.googleapis.com"} {
		data := maps.Clone(g)
		data["resourceOrigin"] = origin
		if err := validateCode(data); err != nil {
			t.Fatal(err)
		}
	}
	for key, invalid := range map[string][]string{
		"authorizationUrl": {"https://accounts.google.com/o/oauth2/v2/auth/", "https://accounts.google.com.evil.invalid/o/oauth2/v2/auth", "https://accounts.google.com/o/oauth2/v2/auth?prompt=none"},
		"tokenUrl":         {"https://oauth2.googleapis.com/token#", "https://oauth2.googleapis.com:443/token", "https://oauth2.googleapis.com/other", "https://example.invalid/token"},
		"resourceOrigin":   {"https://example.invalid", "https://www.googleapis.com.evil.invalid", "https://sheets.googleapis.com/drive", "https://calendar.googleapis.com", "http://localhost", "https://gmail.googleapis.com:8443"},
	} {
		for _, value := range invalid {
			data := maps.Clone(g)
			data[key] = value
			if err := validateCode(data); err == nil {
				t.Errorf("accepted %s=%s", key, value)
			}
		}
	}
}
