// Package ui holds what every Mbongo page shares: the theme, the top bar and the theme switch.
package ui

import (
	"embed"
	"html/template"
	"net/http"
	"sync/atomic"
)

//go:embed ui.css ui.js ui.html
var files embed.FS

const base = "/_mbongo/ui/"

var portal atomic.Bool

// SetPortal shows the sign-in button in the top bar, on the demo only.
func SetPortal(on bool) { portal.Store(on) }

func Portal() bool { return portal.Load() }

// Add parses the shared templates, "ui-head" and "ui-bar", into a page's own set.
func Add(t *template.Template) *template.Template {
	return template.Must(t.Funcs(template.FuncMap{"portal": portal.Load}).ParseFS(files, "ui.html"))
}

func Routes(mux *http.ServeMux) {
	for _, name := range []string{"ui.css", "ui.js"} {
		mux.HandleFunc("GET "+base+name, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, files, name)
		})
	}
}

// BaseURL is the address the visitor used, so canonical and preview links point to the demo's own
// domain and to localhost for someone running Mbongo themselves.
func BaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p == "https" || p == "http" {
		scheme = p
	}
	return scheme + "://" + r.Host
}
