package server

import (
	"embed"
	"fmt"
	"html/template"
	"net/http"

	"github.com/chrismoussounda/mbongo/internal/docs"
	"github.com/chrismoussounda/mbongo/internal/i18n"
	"github.com/chrismoussounda/mbongo/internal/ui"
)

//go:embed home.html
var homePage string

//go:embed site
var site embed.FS

var homePages = i18n.Sets(ui.Add(template.Must(template.New("home").Funcs(i18n.Funcs(i18n.EN)).Parse(homePage))))

var siteFiles = map[string]string{
	"/favicon.svg":          "image/svg+xml",
	"/favicon.ico":          "image/x-icon",
	"/apple-touch-icon.png": "image/png",
	"/icon-192.png":         "image/png",
	"/icon-512.png":         "image/png",
	"/og.png":               "image/png",
	"/og-fr.png":            "image/png",
}

const manifest = `{
  "name": "Mbongo",
  "short_name": "Mbongo",
  "description": "A fake MTN MoMo and Airtel Money operator for Congo-Brazzaville.",
  "start_url": "/",
  "display": "browser",
  "background_color": "#0f766e",
  "theme_color": "#0f766e",
  "icons": [
    {"src": "/icon-192.png", "sizes": "192x192", "type": "image/png"},
    {"src": "/icon-512.png", "sizes": "512x512", "type": "image/png"}
  ]
}
`

func siteRoutes(mux *http.ServeMux, version string) {
	docs.Routes(mux, version)
	for path, lang := range map[string]i18n.Lang{"/": i18n.EN, "/fr/": i18n.FR} {
		mux.HandleFunc("GET "+path+"{$}", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = homePages[lang].Execute(w, struct {
				Version, Base, Path string
				Portal              bool
			}{version, ui.BaseURL(r), path, ui.Portal()})
		})
	}
	for path, contentType := range siteFiles {
		body, err := site.ReadFile("site" + path)
		if err != nil {
			panic(err)
		}
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Cache-Control", "public, max-age=86400")
			_, _ = w.Write(body)
		})
	}
	mux.HandleFunc("GET /manifest.webmanifest", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/manifest+json")
		_, _ = w.Write([]byte(manifest))
	})
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = fmt.Fprintf(w, "User-agent: *\nDisallow: /_mbongo/\n\nSitemap: %s/sitemap.xml\n", ui.BaseURL(r)) //nolint:gosec // plain text, never sniffed as HTML
	})
	mux.HandleFunc("GET /sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		base := template.HTMLEscapeString(ui.BaseURL(r))
		alternates := fmt.Sprintf(`<xhtml:link rel="alternate" hreflang="en" href="%[1]s/"/>`+
			`<xhtml:link rel="alternate" hreflang="fr" href="%[1]s/fr/"/>`+
			`<xhtml:link rel="alternate" hreflang="x-default" href="%[1]s/"/>`, base)
		_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:xhtml="http://www.w3.org/1999/xhtml">
<url><loc>%[1]s/</loc>%[2]s</url>
<url><loc>%[1]s/fr/</loc>%[2]s</url>
`, base, alternates)
		for _, p := range docs.Paths() {
			_, _ = fmt.Fprintf(w, "<url><loc>%s%s</loc></url>\n", base, p)
		}
		_, _ = fmt.Fprint(w, "</urlset>\n")
	})
}
