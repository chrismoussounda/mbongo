package portal_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/clock"
	"github.com/chrismoussounda/mbongo/internal/portal"
)

type fakeGitHub struct {
	*httptest.Server
	challenge string
	exchanged url.Values
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.exchanged = r.PostForm
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if r.PostForm.Get("code") != "good-code" || r.PostForm.Get("client_secret") != "secret" ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad_verification_code"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "gho_test", "token_type": "bearer"})
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gho_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "login": "octocat", "email": "never@stored.example"})
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

type site struct {
	t     *testing.T
	mux   *http.ServeMux
	clock *clock.Manual
	gh    *fakeGitHub
	p     *portal.Portal
}

func newSite(t *testing.T) *site {
	ctx := context.Background()
	c := clock.NewManual(time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC))
	books, err := bank.Open(ctx, filepath.Join(t.TempDir(), "p.db"), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = books.Close() })
	gh := newFakeGitHub(t)
	p, err := portal.New(ctx, books.DB(), c, portal.Config{ClientID: "id", ClientSecret: "secret",
		AuthorizeURL: gh.URL + "/login/oauth/authorize", TokenURL: gh.URL + "/login/oauth/access_token", UserURL: gh.URL + "/user"},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	p.Routes(mux)
	return &site{t: t, mux: mux, clock: c, gh: gh, p: p}
}

func (s *site) do(method, target string, cookies []*http.Cookie, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	return w
}

func cookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (s *site) signIn() *http.Cookie {
	start := s.do(http.MethodGet, "/_mbongo/auth/github", nil, "")
	loc, _ := url.Parse(start.Header().Get("Location"))
	q := loc.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != "http://example.com/_mbongo/auth/github/callback" ||
		q.Has("scope") {
		s.t.Fatalf("authorize URL: %s", loc)
	}
	s.gh.challenge = q.Get("code_challenge")
	state := cookie(start, "__Host-mbongo-oauth")
	if state == nil || !state.HttpOnly || !state.Secure || state.SameSite != http.SameSiteLaxMode {
		s.t.Fatalf("state cookie: %+v", state)
	}
	back := s.do(http.MethodGet, "/_mbongo/auth/github/callback?code=good-code&state="+q.Get("state"), []*http.Cookie{state}, "")
	session := cookie(back, "__Host-mbongo-session")
	if back.Code != http.StatusFound || session == nil || !session.HttpOnly || !session.Secure || session.Path != "/" {
		s.t.Fatalf("callback: %d %+v\n%s", back.Code, session, back.Body)
	}
	return session
}

func TestSignsInWithGitHubAndOut(t *testing.T) {
	s := newSite(t)
	session := s.signIn()
	if s.gh.exchanged.Get("redirect_uri") != "http://example.com/_mbongo/auth/github/callback" {
		t.Errorf("token exchange redirect_uri: %q", s.gh.exchanged.Get("redirect_uri"))
	}

	page := s.do(http.MethodGet, "/_mbongo/account/", []*http.Cookie{session}, "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "octocat") ||
		page.Header().Get("X-Robots-Tag") != "noindex" || page.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("account: %d %v", page.Code, page.Header())
	}
	if me := s.do(http.MethodGet, "/_mbongo/auth/me", []*http.Cookie{session}, ""); !strings.Contains(me.Body.String(), `"login":"octocat"`) {
		t.Errorf("me: %s", me.Body)
	}

	if w := s.do(http.MethodPost, "/_mbongo/auth/logout", []*http.Cookie{session}, "https://evil.example"); w.Code != http.StatusForbidden {
		t.Errorf("cross-site sign-out: %d", w.Code)
	}
	if w := s.do(http.MethodPost, "/_mbongo/auth/logout", []*http.Cookie{session}, "http://example.com"); w.Code != http.StatusSeeOther {
		t.Errorf("sign-out: %d", w.Code)
	}
	if me := s.do(http.MethodGet, "/_mbongo/auth/me", []*http.Cookie{session}, ""); me.Code != http.StatusNoContent {
		t.Errorf("session still works after sign-out: %d", me.Code)
	}
}

func TestRefusesAForeignState(t *testing.T) {
	s := newSite(t)
	start := s.do(http.MethodGet, "/_mbongo/auth/github", nil, "")
	state := cookie(start, "__Host-mbongo-oauth")
	for _, cookies := range [][]*http.Cookie{{state}, nil} {
		w := s.do(http.MethodGet, "/_mbongo/auth/github/callback?code=good-code&state=someone-elses", cookies, "")
		if w.Code != http.StatusBadRequest || cookie(w, "__Host-mbongo-session") != nil {
			t.Errorf("foreign state: %d", w.Code)
		}
	}
}

func TestSessionsEndAfterAWeek(t *testing.T) {
	s := newSite(t)
	session := s.signIn()
	s.clock.Advance(7*24*time.Hour + time.Second)
	if me := s.do(http.MethodGet, "/_mbongo/auth/me", []*http.Cookie{session}, ""); me.Code != http.StatusNoContent {
		t.Errorf("expired session still works: %d", me.Code)
	}
	if err := s.p.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w := s.do(http.MethodGet, "/_mbongo/account/", []*http.Cookie{session}, ""); w.Code != http.StatusFound {
		t.Errorf("account without a session: %d", w.Code)
	}
}

func TestNeedsTheGitHubApp(t *testing.T) {
	if _, err := portal.New(context.Background(), nil, clock.Real{}, portal.Config{}, nil); err == nil {
		t.Error("started without a client id and secret")
	}
}
