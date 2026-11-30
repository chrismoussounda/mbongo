package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chrismoussounda/mbongo/internal/server"
	"github.com/chrismoussounda/mbongo/internal/ui"
)

type pinger struct{ err error }

func (p pinger) Ping(context.Context) error { return p.err }

func newServer() http.Handler {
	return server.New(slog.New(slog.NewTextHandler(io.Discard, nil)), "test", pinger{})
}

func TestHealthFailsWhenStorageIsDown(t *testing.T) {
	h := server.New(slog.New(slog.NewTextHandler(io.Discard, nil)), "test", pinger{errors.New("gone")})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestHealthSaysOK(t *testing.T) {
	rec := httptest.NewRecorder()
	newServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("content type = %q", got)
	}
	var body map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["status"] != "ok" || body["version"] != "test" {
		t.Errorf("body = %v", body)
	}
}

func TestUnknownPathIs404(t *testing.T) {
	rec := httptest.NewRecorder()
	newServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nowhere", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestHealthRefusesPost(t *testing.T) {
	rec := httptest.NewRecorder()
	newServer().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/healthz", nil))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestPanicBecomes500(t *testing.T) {
	h := server.Recover(slog.New(slog.NewTextHandler(io.Discard, nil)))(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }),
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestAbortedHandlerStaysAborted(t *testing.T) {
	h := server.Recover(quiet())(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	defer func() {
		if got := recover(); got != http.ErrAbortHandler { //nolint:errorlint // comparing the panic value
			t.Fatalf("recovered %v, want http.ErrAbortHandler", got)
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestPanicAfterTheResponseStartedAborts(t *testing.T) {
	h := server.Recover(quiet())(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("half"))
		panic("boom")
	}))
	rec := httptest.NewRecorder()
	defer func() {
		if got := recover(); got != http.ErrAbortHandler { //nolint:errorlint // comparing the panic value
			t.Fatalf("recovered %v, want http.ErrAbortHandler", got)
		}
		if rec.Body.String() != "half" {
			t.Fatalf("body = %q, a 500 was written after the response started", rec.Body.String())
		}
	}()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
}

type flushRecorder struct {
	*httptest.ResponseRecorder
	flushed bool
}

func (f *flushRecorder) Flush() { f.flushed = true }

func TestHandlersCanStillFlush(t *testing.T) {
	h := server.Recover(quiet())(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}
	}))
	rec := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !rec.flushed {
		t.Fatal("the real writer was never flushed")
	}
}

func TestHomeSaysWhatMbongoIs(t *testing.T) {
	rec := httptest.NewRecorder()
	newServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Errorf("content type = %q", got)
	}
	body := rec.Body.String()
	for _, want := range []string{"never moves real money", `href="/_mbongo/phone/"`, `href="/_mbongo/report/"`, "Version test"} {
		if !strings.Contains(body, want) {
			t.Errorf("home page lacks %q", want)
		}
	}
}

func TestHomeOffersAKeyOnTheDemoOnly(t *testing.T) {
	for _, on := range []bool{false, true} {
		ui.SetPortal(on)
		rec := httptest.NewRecorder()
		newServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/fr/", nil))
		if got := strings.Contains(rec.Body.String(), `href="/_mbongo/account/">Obtenir une clé`); got != on {
			t.Errorf("portal %v: get-a-key link shown = %v", on, got)
		}
	}
	ui.SetPortal(false)
}

func TestUnknownPathsStayNotFound(t *testing.T) {
	rec := httptest.NewRecorder()
	newServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nothing-here", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestHomeLinksPointToTheAddressUsed(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "mbongo.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	newServer().ServeHTTP(rec, req)

	for _, want := range []string{
		`<link rel="canonical" href="https://mbongo.example/">`,
		`<meta property="og:image" content="https://mbongo.example/og.png">`,
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("home page lacks %s", want)
		}
	}
}

func TestSiteFilesAreServed(t *testing.T) {
	for path, contentType := range map[string]string{
		"/favicon.svg":          "image/svg+xml",
		"/favicon.ico":          "image/x-icon",
		"/apple-touch-icon.png": "image/png",
		"/icon-192.png":         "image/png",
		"/icon-512.png":         "image/png",
		"/og.png":               "image/png",
		"/manifest.webmanifest": "application/manifest+json",
		"/robots.txt":           "text/plain; charset=utf-8",
		"/sitemap.xml":          "application/xml",
	} {
		rec := httptest.NewRecorder()
		newServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != contentType || rec.Body.Len() == 0 {
			t.Errorf("%s: status %d, type %q, %d bytes", path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
		}
	}
}

func TestRobotsKeepsCrawlersOffTheLivePages(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
	req.Host = "mbongo.example"
	rec := httptest.NewRecorder()
	newServer().ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, "Disallow: /_mbongo/") || !strings.Contains(body, "Sitemap: http://mbongo.example/sitemap.xml") {
		t.Errorf("robots.txt = %q", body)
	}
}

func TestHomeInFrenchAtItsOwnAddress(t *testing.T) {
	rec := httptest.NewRecorder()
	newServer().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/fr/", nil))

	body := rec.Body.String()
	for _, want := range []string{
		`<html lang="fr">`,
		"Il ne déplace jamais de vrai argent",
		`<link rel="alternate" hreflang="en" href="http://example.com/">`,
		`<link rel="alternate" hreflang="x-default" href="http://example.com/">`,
		`<link rel="canonical" href="http://example.com/fr/">`,
		`content="http://example.com/og-fr.png"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("French home lacks %s", want)
		}
	}
}

func TestHomeStaysEnglishWhateverTheBrowserSays(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Language", "fr-FR,fr;q=0.9")
	rec := httptest.NewRecorder()
	newServer().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<html lang="en">`) {
		t.Errorf("status %d; the English home must not switch or redirect", rec.Code)
	}
}
