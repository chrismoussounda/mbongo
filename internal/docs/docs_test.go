package docs

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/chrismoussounda/mbongo"
	"github.com/chrismoussounda/mbongo/internal/i18n"
)

func TestEveryDocIsInTheMenu(t *testing.T) {
	found, err := fs.Glob(mbongo.Docs, "docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		if !slices.Contains(files, f) {
			t.Errorf("%s is not in the side menu", f)
		}
	}
}

func TestLinksPointAtPagesHereAndFilesOnGitHub(t *testing.T) {
	l := links{dir: "docs", paths: map[string]string{"README.md": "/docs/", "docs/mtn.md": "/docs/mtn"}}
	for dest, want := range map[string]string{
		"mtn.md":                "/docs/mtn",
		"mtn.md#collections":    "/docs/mtn#collections",
		"../README.md":          "/docs/",
		"../checks/e2e/run.py":  source + "checks/e2e/run.py",
		"../CHANGELOG.md":       source + "CHANGELOG.md",
		"#local":                "#local",
		"https://example.com/x": "https://example.com/x",
		"/healthz":              "/healthz",
	} {
		if got := l.resolve(dest); got != want {
			t.Errorf("%s: got %s, want %s", dest, got, want)
		}
	}
}

func TestNoRenderedLinkIsBroken(t *testing.T) {
	href := regexp.MustCompile(`href="([^"]*)"`)
	for _, p := range pages {
		for _, m := range href.FindAllStringSubmatch(string(p.Body), -1) {
			link := m[1]
			switch {
			case strings.HasPrefix(link, "https://"), strings.HasPrefix(link, "http://localhost"), strings.HasPrefix(link, "#"):
			case strings.HasPrefix(link, "/docs/"):
				if !slices.Contains(Paths(), strings.SplitN(link, "#", 2)[0]) {
					t.Errorf("%s: %s is not a docs page", p.File, link)
				}
			default:
				t.Errorf("%s: %s would not work in the app", p.File, link)
			}
		}
	}
}

func TestPagesHaveATitleAndADescription(t *testing.T) {
	for _, p := range pages {
		if p.Title == "" || p.Description == "" || len(p.Description) > 165 {
			t.Errorf("%s: title %q, description %q", p.File, p.Title, p.Description)
		}
	}
}

func TestServesThePages(t *testing.T) {
	mux := http.NewServeMux()
	Routes(mux, "test")
	get := func(path string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}

	w := get("/docs/", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `<link rel="canonical" href="http://example.com/docs/">`) {
		t.Fatalf("/docs/: %d\n%s", w.Code, w.Body)
	}
	if !strings.HasPrefix(w.Header().Get("Content-Security-Policy"), "default-src 'self'") {
		t.Error("no CSP")
	}
	if w := get("/docs/mtn", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `<a href="/docs/mtn" aria-current="page">`) {
		t.Errorf("/docs/mtn: %d", w.Code)
	}
	if w := get("/docs", nil); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/docs/" {
		t.Errorf("/docs: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := get("/docs/nowhere", nil); w.Code != http.StatusNotFound {
		t.Errorf("/docs/nowhere: %d", w.Code)
	}

	body := get("/docs/", &http.Cookie{Name: i18n.Cookie, Value: "fr"}).Body.String()
	if !strings.Contains(body, `<html lang="fr">`) || !strings.Contains(body, `<article class="card doc" lang="en">`) {
		t.Error("French chrome around the English text expected")
	}
}
