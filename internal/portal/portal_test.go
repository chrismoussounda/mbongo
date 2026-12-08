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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrismoussounda/mbongo/internal/airtel"
	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/clock"
	"github.com/chrismoussounda/mbongo/internal/faults"
	"github.com/chrismoussounda/mbongo/internal/mtn"
	"github.com/chrismoussounda/mbongo/internal/pawapay"
	"github.com/chrismoussounda/mbongo/internal/phone"
	"github.com/chrismoussounda/mbongo/internal/portal"
	"github.com/chrismoussounda/mbongo/internal/report"
)

type fakeGitHub struct {
	*httptest.Server
	challenge string
	exchanged url.Values
	id        int
	login     string
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{id: 42, login: "octocat"}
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
		_ = json.NewEncoder(w).Encode(map[string]any{"id": f.id, "login": f.login, "email": "never@stored.example"})
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

type site struct {
	t       *testing.T
	mux     *http.ServeMux
	clock   *clock.Manual
	gh      *fakeGitHub
	p       *portal.Portal
	rules   *faults.Injector
	journal *report.Recorder
	books   *bank.Bank
	am      *airtel.Service
	pp      *pawapay.Service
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
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	momo, err := mtn.New(ctx, books, logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	am, err := airtel.New(ctx, books, logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	pp, err := pawapay.New(ctx, books, logger, nil)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := faults.New(ctx, books.DB())
	if err != nil {
		t.Fatal(err)
	}
	journal, err := report.New(ctx, books.DB(), c, logger)
	if err != nil {
		t.Fatal(err)
	}
	p, err := portal.New(ctx, books.DB(), c, portal.Config{ClientID: "id", ClientSecret: "secret",
		AuthorizeURL: gh.URL + "/login/oauth/authorize", TokenURL: gh.URL + "/login/oauth/access_token", UserURL: gh.URL + "/user"},
		momo, am, pp, rules, journal, logger)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	p.Routes(mux)
	return &site{t: t, mux: mux, clock: c, gh: gh, p: p, rules: rules, journal: journal, books: books, am: am, pp: pp}
}

func (s *site) do(method, target string, cookies []*http.Cookie, origin string) *httptest.ResponseRecorder {
	return s.post(method, target, cookies, origin, nil)
}

func (s *site) post(method, target string, cookies []*http.Cookie, origin string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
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
	if _, err := portal.New(context.Background(), nil, clock.Real{}, portal.Config{}, nil, nil, nil, nil, nil, nil); err == nil {
		t.Error("started without a client id and secret")
	}
}

func TestWorkspaceHandsOutKeysToItsOwnerOnly(t *testing.T) {
	s := newSite(t)
	alice := []*http.Cookie{s.signIn()}
	const here = "http://example.com"
	form := func(kv ...string) url.Values {
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v
	}

	for range 2 {
		if w := s.post(http.MethodPost, "/_mbongo/account/mtn/subscriptions", alice, here, form("product", "collection")); w.Code != http.StatusSeeOther {
			t.Fatalf("subscribe: %d %s", w.Code, w.Body)
		}
	}
	if w := s.post(http.MethodPost, "/_mbongo/account/mtn/api-users", alice, here, form("product", "collection", "callbackHost", "shop.example")); w.Code != http.StatusSeeOther {
		t.Fatalf("api user: %d %s", w.Code, w.Body)
	}
	if w := s.post(http.MethodPost, "/_mbongo/account/mtn/api-users", alice, here, form("product", "collection", "callbackHost", "https://Pasted.Example/momo/cb")); w.Code != http.StatusSeeOther {
		t.Fatalf("api user from a pasted URL: %d %s", w.Code, w.Body)
	}
	if w := s.post(http.MethodPost, "/_mbongo/account/airtel/apps", alice, here, form("name", "Alice app", "callbackUrl", "https://alice.example/cb")); w.Code != http.StatusSeeOther {
		t.Fatalf("airtel app: %d %s", w.Code, w.Body)
	}
	page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String()
	if strings.Count(page, "Subscription key") != 1 || !strings.Contains(page, "shop.example") || !strings.Contains(page, "mtncongo") ||
		!strings.Contains(page, "<td>pasted.example</td>") || !strings.Contains(page, "Alice app") || !strings.Contains(page, "<code>1234</code>") {
		t.Fatalf("alice's workspace:\n%s", page)
	}

	for _, bad := range []struct {
		path string
		form url.Values
		want string
	}{
		{"/_mbongo/account/mtn/api-users", form("product", "disbursement", "callbackHost", "shop.example"), "Get a key for that product first."},
		{"/_mbongo/account/mtn/api-users", form("product", "collection", "callbackHost", "not a host"), "Give a callback host"},
		{"/_mbongo/account/mtn/api-users", form("product", "collection", "callbackHost", "shop"), "Give a callback host"},
		{"/_mbongo/account/mtn/api-users", form("product", "collection", "callbackHost", "ftp://shop.example"), "Give a callback host"},
		{"/_mbongo/account/airtel/apps", form("name", "x", "callbackUrl", "https://not a host/cb"), "Give a full callback URL"},
		{"/_mbongo/account/airtel/apps", form("name", ""), "Give the app a name."},
		{"/_mbongo/account/airtel/apps", form("name", "x", "callbackUrl", "javascript:alert(1)"), "Give a full callback URL"},
	} {
		if w := s.post(http.MethodPost, bad.path, alice, here, bad.form); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), bad.want) {
			t.Errorf("%s %v: %d", bad.path, bad.form, w.Code)
		}
	}
	if w := s.post(http.MethodPost, "/_mbongo/account/airtel/apps", alice, "https://evil.example", form("name", "x")); w.Code != http.StatusForbidden {
		t.Errorf("cross-site form: %d", w.Code)
	}
	r := httptest.NewRequest(http.MethodPost, "/_mbongo/account/airtel/apps", strings.NewReader(form("name", "From the page").Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "null")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.AddCookie(alice[0])
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther {
		t.Errorf("a browser posting from the no-referrer page was refused: %d", w.Code)
	}
	if w := s.post(http.MethodPost, "/_mbongo/account/airtel/apps", nil, here, form("name", "x")); w.Code != http.StatusSeeOther ||
		w.Header().Get("Location") != "/_mbongo/auth/github" {
		t.Errorf("signed out form: %d %s", w.Code, w.Header().Get("Location"))
	}

	s.gh.id, s.gh.login = 7, "bob"
	bob := []*http.Cookie{s.signIn()}
	page = s.do(http.MethodGet, "/_mbongo/account/", bob, "").Body.String()
	if !strings.Contains(page, "bob") || strings.Contains(page, "Alice app") || strings.Contains(page, "shop.example") ||
		strings.Contains(page, "Subscription key") {
		t.Errorf("bob sees alice's keys:\n%s", page)
	}
}

func TestTheWorkspaceTokenIsShownOnceAndOwnsTheWorkspacesClients(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	alice := []*http.Cookie{s.signIn()}
	const here = "http://example.com"
	post := func(path string, form url.Values) *httptest.ResponseRecorder {
		return s.post(http.MethodPost, path, alice, here, form)
	}
	post("/_mbongo/account/airtel/apps", url.Values{"name": {"Alice app"}})
	post("/_mbongo/account/mtn/subscriptions", url.Values{"product": {"collection"}})
	post("/_mbongo/account/mtn/api-users", url.Values{"product": {"collection"}, "callbackHost": {"alice.example"}})

	created := post("/_mbongo/account/token", nil)
	token := regexp.MustCompile(`mbongo_[A-Za-z0-9_-]{43}`).FindString(created.Body.String())
	if created.Code != http.StatusOK || token == "" {
		t.Fatalf("token page: %d", created.Code)
	}
	if again := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String(); strings.Contains(again, token) || !strings.Contains(again, "Created on 2026-11-29") {
		t.Error("the token is shown again, or its date is not")
	}
	if page := created.Body.String(); !strings.Contains(page, `&lt;script src="http://example.com/_mbongo/embed.js"&gt;`) ||
		!strings.Contains(page, "curl -X POST http://example.com/_mbongo/phone-links") {
		t.Errorf("the embed card:\n%s", page)
	}

	page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String()
	airtelID := regexp.MustCompile(`<td>Alice app</td><td><code>([0-9a-f-]{36})</code>`).FindStringSubmatch(page)
	mtnID := regexp.MustCompile(`<tr><td><code>([0-9a-f-]{36})</code></td>`).FindStringSubmatch(page)
	if airtelID == nil || mtnID == nil {
		t.Fatalf("ids not found:\n%s", page)
	}
	if !s.p.Owns(ctx, token, "airtel", airtelID[1]) || !s.p.Owns(ctx, token, "mtn", mtnID[1]) {
		t.Error("the token does not own its workspace's clients")
	}
	if s.p.Owns(ctx, token, "mtn", airtelID[1]) || s.p.Owns(ctx, "mbongo_nope", "airtel", airtelID[1]) {
		t.Error("ownership leaks across operators or tokens")
	}

	s.gh.id, s.gh.login = 7, "bob"
	bob := []*http.Cookie{s.signIn()}
	bobToken := regexp.MustCompile(`mbongo_[A-Za-z0-9_-]{43}`).FindString(s.post(http.MethodPost, "/_mbongo/account/token", bob, here, nil).Body.String())
	if s.p.Owns(ctx, bobToken, "airtel", airtelID[1]) {
		t.Error("bob's token owns alice's app")
	}

	post("/_mbongo/account/token", nil)
	if s.p.Owns(ctx, token, "airtel", airtelID[1]) {
		t.Error("the replaced token still works")
	}
}

func TestEachFormReturnsToItsOwnSection(t *testing.T) {
	s := newSite(t)
	const here = "http://example.com"
	alice := []*http.Cookie{s.signIn()}
	lands := func(path string, form url.Values, section string) {
		t.Helper()
		if w := s.post(http.MethodPost, path, alice, here, form); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_mbongo/account/#"+section {
			t.Errorf("%s: %d %q\n%s", path, w.Code, w.Header().Get("Location"), w.Body)
		}
	}
	lands("/_mbongo/account/airtel/apps", url.Values{"name": {"Alice app"}}, "airtel")
	lands("/_mbongo/account/mtn/subscriptions", url.Values{"product": {"collection"}}, "mtn")
	lands("/_mbongo/account/mtn/subscriptions", url.Values{"product": {"collection"}}, "mtn")
	lands("/_mbongo/account/mtn/api-users", url.Values{"product": {"collection"}, "callbackHost": {"app.example.com"}}, "mtn")
	page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String()
	id := regexp.MustCompile(`<td>Alice app</td><td><code>([0-9a-f-]{36})</code>`).FindStringSubmatch(page)
	if id == nil {
		t.Fatalf("new app:\n%s", page)
	}
	for _, section := range []string{"mtn", "airtel", "rules", "reports", "phones", "token"} {
		if !strings.Contains(page, `id="`+section+`"`) {
			t.Errorf("no section %q", section)
		}
	}
	app := url.Values{"operator": {"airtel"}, "client": {id[1]}}
	lands("/_mbongo/account/fund", url.Values{"operator": app["operator"], "client": app["client"], "amount": {"1000"}}, "airtel")
	lands("/_mbongo/account/auto-approve", url.Values{"operator": app["operator"], "client": app["client"], "on": {"true"}}, "airtel")
	lands("/_mbongo/account/turn-on", app, "airtel")
	lands("/_mbongo/account/rules", url.Values{"client": {"airtel " + id[1]}, "fault": {"maintenance"}, "times": {"0"}}, "rules")
	rules, _ := s.rules.List(context.Background())
	if len(rules) != 1 {
		t.Fatalf("rules: %+v", rules)
	}
	lands("/_mbongo/account/rules/remove", url.Values{"id": {strconv.FormatInt(rules[0].ID, 10)}}, "rules")
	lands("/_mbongo/account/runs", url.Values{"client": {"airtel " + id[1]}}, "reports")
}

func TestAddsMoneyToItsOwnWalletsOnly(t *testing.T) {
	s := newSite(t)
	const here = "http://example.com"
	alice := []*http.Cookie{s.signIn()}
	s.post(http.MethodPost, "/_mbongo/account/airtel/apps", alice, here, url.Values{"name": {"Alice app"}})
	page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String()
	id := regexp.MustCompile(`<td>Alice app</td><td><code>([0-9a-f-]{36})</code>`).FindStringSubmatch(page)
	if id == nil || !strings.Contains(page, `<td class="num">0 XAF</td>`) {
		t.Fatalf("new app:\n%s", page)
	}
	fund := func(who []*http.Cookie, amount string) *httptest.ResponseRecorder {
		return s.post(http.MethodPost, "/_mbongo/account/fund", who, here, url.Values{"operator": {"airtel"}, "client": {id[1]}, "amount": {amount}})
	}

	if w := fund(alice, "250000"); w.Code != http.StatusSeeOther {
		t.Fatalf("fund: %d %s", w.Code, w.Body)
	}
	for _, bad := range []string{"", "-5", "12.5", "lots"} {
		if w := fund(alice, bad); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "positive amount in XAF") {
			t.Errorf("amount %q: %d", bad, w.Code)
		}
	}
	s.gh.id, s.gh.login = 7, "bob"
	if w := fund([]*http.Cookie{s.signIn()}, "1000"); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "not in your workspace") {
		t.Errorf("bob funds alice's app: %d", w.Code)
	}
	if page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String(); !strings.Contains(page, `<td class="num">250000 XAF</td>`) {
		t.Errorf("balance after funding:\n%s", page)
	}
}

func TestTurnsAutoApproveOnForItsOwnClientsOnly(t *testing.T) {
	s := newSite(t)
	const here = "http://example.com"
	alice := []*http.Cookie{s.signIn()}
	s.post(http.MethodPost, "/_mbongo/account/airtel/apps", alice, here, url.Values{"name": {"Alice app"}})
	page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String()
	id := regexp.MustCompile(`<td>Alice app</td><td><code>([0-9a-f-]{36})</code>`).FindStringSubmatch(page)
	if id == nil || !strings.Contains(page, `aria-checked="false"`) {
		t.Fatalf("new app:\n%s", page)
	}
	toggle := func(who []*http.Cookie, on string) *httptest.ResponseRecorder {
		return s.post(http.MethodPost, "/_mbongo/account/auto-approve", who, here, url.Values{"operator": {"airtel"}, "client": {id[1]}, "on": {on}})
	}
	if w := toggle(alice, "true"); w.Code != http.StatusSeeOther {
		t.Fatalf("turn on: %d %s", w.Code, w.Body)
	}
	if page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String(); !strings.Contains(page, `aria-checked="true"`) {
		t.Error("auto-approve not shown as on")
	}
	s.gh.id, s.gh.login = 7, "bob"
	if w := toggle([]*http.Cookie{s.signIn()}, "false"); w.Code != http.StatusBadRequest {
		t.Errorf("bob turns alice's app off: %d", w.Code)
	}
}

func TestAddsFaultRulesForItsOwnClientsOnly(t *testing.T) {
	s := newSite(t)
	const here = "http://example.com"
	alice := []*http.Cookie{s.signIn()}
	s.post(http.MethodPost, "/_mbongo/account/airtel/apps", alice, here, url.Values{"name": {"Alice app"}})
	page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String()
	id := regexp.MustCompile(`<td>Alice app</td><td><code>([0-9a-f-]{36})</code>`).FindStringSubmatch(page)
	if id == nil {
		t.Fatalf("new app:\n%s", page)
	}
	add := func(who []*http.Cookie, operation, fault string) *httptest.ResponseRecorder {
		return s.post(http.MethodPost, "/_mbongo/account/rules", who, here, url.Values{"client": {"airtel " + id[1]},
			"operation": {operation}, "fault": {fault}, "times": {"2"}})
	}

	if w := add(alice, "collection", "maintenance"); w.Code != http.StatusSeeOther {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	if w := add(alice, "requesttopay", "maintenance"); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "unknown operation") {
		t.Errorf("an MTN call on an Airtel app: %d", w.Code)
	}
	rules, _ := s.rules.List(context.Background())
	if len(rules) != 1 || rules[0].Client != id[1] || rules[0].Times != 2 {
		t.Fatalf("rules: %+v", rules)
	}
	if page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String(); !strings.Contains(page, "<td>Airtel · Alice app</td><td><code>collection</code>") {
		t.Errorf("rule not listed:\n%s", page)
	}

	s.gh.id, s.gh.login = 7, "bob"
	bob := []*http.Cookie{s.signIn()}
	if w := add(bob, "collection", "stuck"); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "not in your workspace") {
		t.Errorf("bob adds a rule to alice's app: %d", w.Code)
	}
	if page := s.do(http.MethodGet, "/_mbongo/account/", bob, "").Body.String(); strings.Contains(page, "Alice app") {
		t.Error("bob sees alice's rule")
	}
	remove := func(who []*http.Cookie) {
		s.post(http.MethodPost, "/_mbongo/account/rules/remove", who, here, url.Values{"id": {strconv.FormatInt(rules[0].ID, 10)}})
	}
	remove(bob)
	if left, _ := s.rules.List(context.Background()); len(left) != 1 {
		t.Fatal("bob removed alice's rule")
	}
	remove(alice)
	if left, _ := s.rules.List(context.Background()); len(left) != 0 {
		t.Fatalf("alice's rule stays: %+v", left)
	}
}

func TestStartsARunForItsOwnClientsOnly(t *testing.T) {
	s := newSite(t)
	const here = "http://example.com"
	alice := []*http.Cookie{s.signIn()}
	s.post(http.MethodPost, "/_mbongo/account/airtel/apps", alice, here, url.Values{"name": {"Alice app"}})
	page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String()
	id := regexp.MustCompile(`<td>Alice app</td><td><code>([0-9a-f-]{36})</code>`).FindStringSubmatch(page)
	if id == nil || !strings.Contains(page, `href="/_mbongo/report/airtel/`+id[1]+`"`) {
		t.Fatalf("no report link:\n%s", page)
	}
	start := func(who []*http.Cookie) *httptest.ResponseRecorder {
		return s.post(http.MethodPost, "/_mbongo/account/runs", who, here, url.Values{"client": {"airtel " + id[1]}})
	}
	if w := start(alice); w.Code != http.StatusSeeOther {
		t.Fatalf("new run: %d %s", w.Code, w.Body)
	}
	runs, _ := s.journal.Runs(context.Background(), report.Scope{Operator: "airtel", Client: id[1]})
	if len(runs) != 2 || runs[0].Client != id[1] {
		t.Fatalf("runs: %+v", runs)
	}
	s.gh.id, s.gh.login = 7, "bob"
	if w := start([]*http.Cookie{s.signIn()}); w.Code != http.StatusBadRequest {
		t.Errorf("bob starts a run for alice's app: %d", w.Code)
	}
	if all, _ := s.journal.Runs(context.Background(), report.Scope{}); len(all) != 2 {
		t.Errorf("runs after bob: %+v", all)
	}
}

func (s *site) collect(clientID, secret, msisdn string) {
	s.t.Helper()
	mux := http.NewServeMux()
	s.am.Routes(mux)
	call := func(path, token string, body any) map[string]any {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Country", "CG")
		r.Header.Set("X-Currency", "XAF")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	token := call("/auth/oauth2/token", "", map[string]string{"client_id": clientID, "client_secret": secret,
		"grant_type": "client_credentials"})["access_token"].(string)
	call("/merchant/v1/payments/", token, map[string]any{"reference": "Order 7",
		"subscriber":  map[string]string{"country": "CG", "currency": "XAF", "msisdn": msisdn},
		"transaction": map[string]any{"amount": 100, "country": "CG", "currency": "XAF", "id": "t-" + msisdn}})
}

func TestOpensPhonesAndReportsToTheirOwnerOnly(t *testing.T) {
	s := newSite(t)
	const here = "http://example.com"
	if _, err := s.books.OpenCustomer(context.Background(), bank.Airtel, "055000001", "XAF", 500); err != nil {
		t.Fatal(err)
	}
	alice := []*http.Cookie{s.signIn()}
	s.post(http.MethodPost, "/_mbongo/account/airtel/apps", alice, here, url.Values{"name": {"Alice app"}})
	page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String()
	keys := regexp.MustCompile(`<td>Alice app</td><td><code>([0-9a-f-]{36})</code></td><td><code>([^<]+)</code>`).FindStringSubmatch(page)
	if keys == nil || !strings.Contains(page, "None yet") {
		t.Fatalf("new app:\n%s", page)
	}
	s.collect(keys[1], keys[2], "055000001")
	if page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String(); !strings.Contains(page, `href="/_mbongo/phone/airtel/055000001">Airtel · 055000001`) ||
		!strings.Contains(page, `<a href="/_mbongo/phone/">Phones</a>: approve`) || !strings.Contains(page, `<a href="/_mbongo/report/">Report</a>: what`) {
		t.Errorf("phone not listed:\n%s", page)
	}

	request := func(cookies []*http.Cookie, method string) *http.Request {
		r := httptest.NewRequest(method, "/", nil)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		return r
	}
	sim := []phone.SIM{{Operator: bank.Airtel, Number: "055000001"}}
	if !s.p.SeesPhone(request(alice, http.MethodGet), sim) || !s.p.SeesClient(request(alice, http.MethodGet), "airtel", keys[1]) {
		t.Error("alice can't open her own phone and report")
	}
	if s.p.SeesPhone(request(alice, http.MethodGet), []phone.SIM{{Operator: bank.MTN, Number: "055000001"}}) {
		t.Error("the same number at another operator")
	}
	if sims, ok := s.p.Phones(request(alice, http.MethodGet)); !ok || len(sims) != 1 || sims[0] != sim[0] {
		t.Errorf("alice's phones: %v %v", sims, ok)
	}
	if scopes, ok := s.p.Clients(request(alice, http.MethodGet)); !ok || len(scopes) != 1 ||
		scopes[0] != (report.Scope{Operator: "airtel", Client: keys[1]}) {
		t.Errorf("alice's clients: %v %v", scopes, ok)
	}
	s.gh.id, s.gh.login = 7, "bob"
	bob := []*http.Cookie{s.signIn()}
	for _, who := range [][]*http.Cookie{bob, nil} {
		if s.p.SeesPhone(request(who, http.MethodGet), sim) || s.p.SeesClient(request(who, http.MethodGet), "airtel", keys[1]) {
			t.Errorf("%v opens alice's phone or report", who)
		}
		sims, signedIn := s.p.Phones(request(who, http.MethodGet))
		scopes, _ := s.p.Clients(request(who, http.MethodGet))
		if len(sims) != 0 || len(scopes) != 0 || signedIn != (who != nil) {
			t.Errorf("%v lists %v and %v, signed in %v", who, sims, scopes, signedIn)
		}
	}

	wallet, err := s.am.Account(context.Background(), keys[1])
	if err != nil {
		t.Fatal(err)
	}
	if mine, err := s.p.Merchants(context.Background(), 1); err != nil || len(mine) != 1 || !mine[wallet.ID] {
		t.Errorf("alice's merchant wallets: %v %v", mine, err)
	}
	if theirs, err := s.p.Merchants(context.Background(), 2); err != nil || len(theirs) != 0 {
		t.Errorf("bob's merchant wallets: %v %v", theirs, err)
	}

	w := httptest.NewRecorder()
	s.p.Refuse(w, request(nil, http.MethodGet))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_mbongo/account/" {
		t.Errorf("a refused page: %d %s", w.Code, w.Header().Get("Location"))
	}
	w = httptest.NewRecorder()
	s.p.Refuse(w, request(nil, http.MethodPost))
	if w.Code != http.StatusNotFound {
		t.Errorf("a refused form: %d", w.Code)
	}
}

func TestCapsNewClientsPerWorkspaceAndPerAddress(t *testing.T) {
	s := newSite(t)
	const here = "http://example.com"
	addApp := func(who []*http.Cookie) *httptest.ResponseRecorder {
		return s.post(http.MethodPost, "/_mbongo/account/airtel/apps", who, here, url.Values{"name": {"app"}})
	}
	alice := []*http.Cookie{s.signIn()}
	for i := range portal.MaxClients {
		if w := addApp(alice); w.Code != http.StatusSeeOther {
			t.Fatalf("app %d: %d", i, w.Code)
		}
	}
	if w := addApp(alice); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "the most the demo allows") {
		t.Fatalf("one past the workspace's limit: %d", w.Code)
	}
	s.post(http.MethodPost, "/_mbongo/account/mtn/subscriptions", alice, here, url.Values{"product": {"collection"}})
	key := regexp.MustCompile(`Subscription key <code>([0-9a-f]+)</code>`).FindStringSubmatch(s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String())
	if key == nil {
		t.Fatal("no subscription key")
	}
	if _, err := s.p.NewSandboxUser(httptest.NewRequest(http.MethodPost, "/v1_0/apiuser", nil), key[1]); err == nil {
		t.Error("a sandbox API user past the workspace's limit")
	}
	if done, err := s.p.NewSandboxUser(httptest.NewRequest(http.MethodPost, "/v1_0/apiuser", nil), "not-a-portal-key"); err != nil {
		t.Errorf("a key the portal did not hand out: %v", err)
	} else {
		done()
	}

	for id := 2; id <= 3; id++ {
		s.gh.id, s.gh.login = id, "user"
		who := []*http.Cookie{s.signIn()}
		for range portal.MaxClientsPerIP - portal.MaxClients {
			addApp(who)
		}
	}
	if w := addApp([]*http.Cookie{s.signIn()}); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "from your network") {
		t.Fatalf("one past the address's limit: %d", w.Code)
	}
	s.clock.Advance(25 * time.Hour)
	if err := s.p.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w := addApp([]*http.Cookie{s.signIn()}); w.Code != http.StatusSeeOther {
		t.Errorf("a day later: %d", w.Code)
	}
}

func TestClientsMadeTogetherStayWithinTheLimit(t *testing.T) {
	s := newSite(t)
	alice := []*http.Cookie{s.signIn()}
	var wg sync.WaitGroup
	for range portal.MaxClients + 5 {
		wg.Go(func() {
			s.post(http.MethodPost, "/_mbongo/account/airtel/apps", alice, "http://example.com", url.Values{"name": {"app"}})
		})
	}
	wg.Wait()
	var n int
	if err := s.books.DB().QueryRow("SELECT COUNT(*) FROM portal_clients").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != portal.MaxClients {
		t.Errorf("%d clients, want %d", n, portal.MaxClients)
	}
}

func TestSwitchesIdleClientsOffAndLetsTheOwnerTurnThemBackOn(t *testing.T) {
	s := newSite(t)
	const here = "http://example.com"
	if _, err := s.books.OpenCustomer(context.Background(), bank.Airtel, "055000001", "XAF", 500); err != nil {
		t.Fatal(err)
	}
	alice := []*http.Cookie{s.signIn()}
	for _, name := range []string{"busy", "idle"} {
		s.post(http.MethodPost, "/_mbongo/account/airtel/apps", alice, here, url.Values{"name": {name}})
	}
	page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String()
	keys := map[string][]string{}
	for _, name := range []string{"busy", "idle"} {
		keys[name] = regexp.MustCompile(`<td>` + name + `</td><td><code>([0-9a-f-]{36})</code></td><td><code>([^<]+)</code>`).FindStringSubmatch(page)
	}
	s.clock.Advance(20 * 24 * time.Hour)
	s.collect(keys["busy"][1], keys["busy"][2], "055000001")
	s.clock.Advance(11 * 24 * time.Hour)
	if err := s.p.Expire(context.Background()); err != nil {
		t.Fatal(err)
	}
	busy, _ := s.am.App(context.Background(), keys["busy"][1])
	idle, _ := s.am.App(context.Background(), keys["idle"][1])
	if busy.Off || !idle.Off {
		t.Fatalf("after 31 days: busy off %v, idle off %v", busy.Off, idle.Off)
	}
	alice = []*http.Cookie{s.signIn()}
	if page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String(); strings.Count(page, "Turn back on") != 1 {
		t.Errorf("one button to turn the idle app back on:\n%s", page)
	}

	turnOn := func(who []*http.Cookie) *httptest.ResponseRecorder {
		return s.post(http.MethodPost, "/_mbongo/account/turn-on", who, here, url.Values{"operator": {"airtel"}, "client": {keys["idle"][1]}})
	}
	s.gh.id, s.gh.login = 7, "bob"
	if w := turnOn([]*http.Cookie{s.signIn()}); w.Code != http.StatusBadRequest {
		t.Errorf("bob turns alice's app on: %d", w.Code)
	}
	if w := turnOn(alice); w.Code != http.StatusSeeOther {
		t.Fatalf("turn on: %d", w.Code)
	}
	s.clock.Advance(2 * time.Hour)
	if err := s.p.Expire(context.Background()); err != nil {
		t.Fatal(err)
	}
	if idle, _ := s.am.App(context.Background(), keys["idle"][1]); idle.Off {
		t.Error("switched off again at once")
	}
}

func TestOneBrokenWorkspaceDoesNotStopExpiry(t *testing.T) {
	s := newSite(t)
	s.gh.id, s.gh.login = 7, "bob"
	s.signIn()
	if _, err := s.books.DB().Exec(`INSERT INTO portal_clients (user_id, operator, product, ref, created_at)
		SELECT id, 'airtel', '', 'gone', 0 FROM portal_users`); err != nil {
		t.Fatal(err)
	}
	s.gh.id, s.gh.login = 1, "alice"
	alice := []*http.Cookie{s.signIn()}
	s.post(http.MethodPost, "/_mbongo/account/airtel/apps", alice, "http://example.com", url.Values{"name": {"idle"}})
	id := regexp.MustCompile(`<td>idle</td><td><code>([0-9a-f-]{36})</code>`).FindStringSubmatch(
		s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String())
	if id == nil {
		t.Fatal("no app")
	}
	s.clock.Advance(31 * 24 * time.Hour)
	if err := s.p.Expire(context.Background()); err == nil {
		t.Error("bob's missing app went unreported")
	}
	if idle, _ := s.am.App(context.Background(), id[1]); !idle.Off {
		t.Error("alice's idle app stayed on")
	}
}
