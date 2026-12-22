// Package ui serves the minimal review view (ADR 0033): a static app built
// into the binary that uses the public JSON API with the person's session
// token. It holds no server logic of its own.
package ui

import (
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

//go:embed static/index.html static/app.css static/app.js static/diff.js static/format.js static/icon.svg
var files embed.FS

//go:embed all:dist
var preview embed.FS

// Prefix is where the view is served.
const Prefix = "/ui/"

// CSP lets the page load only its own scripts and styles and talk only to
// its own origin; data from workflows can never become code.
const CSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".json": "application/json",
	".svg":  "image/svg+xml",
}

// Handler serves GET /ui/ (index.html) and the app's files below it.
func Handler() http.Handler {
	static, _ := fs.Sub(files, "static") // cannot fail: the directory is embedded
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, Prefix)
		root := static
		if asset, next := strings.CutPrefix(name, "next/"); next {
			root, _ = fs.Sub(preview, "dist")
			name = asset
		} else if strings.Contains(name, "/") {
			http.NotFound(w, r)
			return
		}
		if name == "" {
			name = "index.html"
		}
		ct, ok := contentTypes[path.Ext(name)]
		b, err := fs.ReadFile(root, name)
		if !ok || err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", ct)
		h.Set("Content-Security-Policy", CSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		_, _ = w.Write(b)
	})
}

// Redirect sends a request to the view.
func Redirect(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, Prefix, http.StatusFound)
}
