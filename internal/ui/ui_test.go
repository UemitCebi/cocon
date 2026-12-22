package ui_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cocon.xebi.io/internal/ui"
)

// TestServe: the view's files are served with their types and the security
// headers; anything else under /ui/ is 404 (ADR 0033).
func TestServe(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("GET "+ui.Prefix, ui.Handler())
	mux.HandleFunc("GET /{$}", ui.Redirect)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		if err != nil {
			return nil, err
		}
		return client.Do(req)
	}

	for path, want := range map[string]string{
		"/ui/next/":             "text/html",
		"/ui/next/bootstrap.js": "text/javascript",
		"/ui/":                  "text/html",
		"/ui/app.js":            "text/javascript",
		"/ui/diff.js":           "text/javascript",
		"/ui/app.css":           "text/css",
		"/ui/format.js":         "text/javascript",
		"/ui/icon.svg":          "image/svg+xml",
	} {
		res, err := get(path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), want) || len(body) == 0 {
			t.Errorf("%s: %d %s (%d bytes)", path, res.StatusCode, res.Header.Get("Content-Type"), len(body))
		}
		if res.Header.Get("Content-Security-Policy") != ui.CSP || res.Header.Get("X-Content-Type-Options") != "nosniff" ||
			res.Header.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: security headers %v", path, res.Header)
		}
	}
	if !strings.Contains(ui.CSP, "script-src 'self'") || strings.Contains(ui.CSP, "unsafe") {
		t.Errorf("CSP %q", ui.CSP)
	}
	for _, path := range []string{"/ui/missing.js", "/ui/../ui.go", "/ui/static/app.js", "/ui/ui.go", "/ui/jstest/ui.test.mjs"} {
		res, err := get(path)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode == 200 {
			t.Errorf("%s is served", path)
		}
	}
	res, err := get("/")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != ui.Prefix {
		t.Errorf("/ redirects %d to %q", res.StatusCode, res.Header.Get("Location"))
	}
}

// TestNoHTMLSinks: the app builds the DOM from text only (ADR 0033).
func TestNoHTMLSinks(t *testing.T) {
	for _, name := range []string{"app.js", "diff.js", "format.js"} {
		res := httptest.NewRecorder()
		ui.Handler().ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), "GET", ui.Prefix+name, nil))
		src := res.Body.String()
		for _, sink := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function"} {
			if strings.Contains(src, sink) {
				t.Errorf("%s uses %s", name, sink)
			}
		}
	}
}
