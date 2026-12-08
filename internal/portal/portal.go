// Package portal lets anyone use the public demo with their own keys: they sign in with GitHub
// and get a workspace, instead of needing the admin token.
package portal

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/chrismoussounda/mbongo/internal/airtel"
	"github.com/chrismoussounda/mbongo/internal/clock"
	"github.com/chrismoussounda/mbongo/internal/faults"
	"github.com/chrismoussounda/mbongo/internal/i18n"
	"github.com/chrismoussounda/mbongo/internal/migrate"
	"github.com/chrismoussounda/mbongo/internal/mtn"
	"github.com/chrismoussounda/mbongo/internal/pawapay"
	"github.com/chrismoussounda/mbongo/internal/report"
	"github.com/chrismoussounda/mbongo/internal/ui"
)

const (
	sessionCookie = "__Host-mbongo-session"
	stateCookie   = "__Host-mbongo-oauth"
	callbackPath  = "/_mbongo/auth/github/callback"
	accountPath   = "/_mbongo/account/"
	sessionLife   = 7 * 24 * time.Hour
	// GitHub's authorization code lives 10 minutes; the state cookie needs no longer.
	stateLife = 10 * time.Minute
)

var steps = []string{
	`CREATE TABLE portal_users (
		id INTEGER PRIMARY KEY,
		github_id INTEGER NOT NULL UNIQUE,
		login TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		seen_at INTEGER NOT NULL);
	CREATE TABLE portal_sessions (
		hash TEXT PRIMARY KEY,
		user_id INTEGER NOT NULL REFERENCES portal_users (id),
		expires_at INTEGER NOT NULL);`,
	`CREATE TABLE portal_clients (
		user_id INTEGER NOT NULL REFERENCES portal_users (id),
		operator TEXT NOT NULL,
		product TEXT NOT NULL,
		ref TEXT NOT NULL UNIQUE,
		created_at INTEGER NOT NULL);`,
	`CREATE TABLE portal_tokens (
		user_id INTEGER PRIMARY KEY REFERENCES portal_users (id),
		hash TEXT NOT NULL UNIQUE,
		created_at INTEGER NOT NULL);`,
	`CREATE TABLE portal_creations (
		ip TEXT NOT NULL,
		at INTEGER NOT NULL);
	CREATE INDEX portal_creations_by_ip ON portal_creations (ip, at);`,
}

type User struct {
	ID    int64
	Login string
}

type Config struct {
	ClientID, ClientSecret string
	// GitHub's addresses; tests point them at a fake.
	AuthorizeURL, TokenURL, UserURL string
}

func (c Config) withDefaults() Config {
	if c.AuthorizeURL == "" {
		c.AuthorizeURL = "https://github.com/login/oauth/authorize"
	}
	if c.TokenURL == "" {
		c.TokenURL = "https://github.com/login/oauth/access_token"
	}
	if c.UserURL == "" {
		c.UserURL = "https://api.github.com/user"
	}
	return c
}

type Portal struct {
	db      *sql.DB
	clock   clock.Clock
	cfg     Config
	client  *http.Client
	mtn     *mtn.Service
	airtel  *airtel.Service
	pawapay *pawapay.Service
	rules   *faults.Injector
	journal *report.Recorder
	logger  *slog.Logger

	mu      sync.Mutex
	expired time.Time
	// creating is held from the limits check until the client exists, so requests sent together
	// cannot all pass.
	creating sync.Mutex
}

//go:embed account.html
var accountPage string

type clientForm struct {
	Operator, Client string
	On               bool
}

var accountPages = i18n.Sets(ui.Add(template.Must(template.New("account").Funcs(i18n.Funcs(i18n.EN)).Funcs(template.FuncMap{
	"client":     func(operator, client string, on bool) clientForm { return clientForm{operator, client, on} },
	"faults":     func() []string { return faults.Faults },
	"operations": func(operator string) []string { return faults.Operations[operator] },
	"maxClients": func() int { return MaxClients },
	"idleDays":   func() int { return int(IdleAfter.Hours() / 24) },
}).Parse(accountPage))))

func New(ctx context.Context, db *sql.DB, c clock.Clock, cfg Config, momo *mtn.Service, am *airtel.Service,
	pp *pawapay.Service, rules *faults.Injector, journal *report.Recorder, logger *slog.Logger) (*Portal, error) {
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, errors.New("portal: MBONGO_GITHUB_CLIENT_ID and MBONGO_GITHUB_CLIENT_SECRET are required")
	}
	if err := migrate.Run(ctx, db, "portal", steps); err != nil {
		return nil, err
	}
	return &Portal{db: db, clock: c, cfg: cfg.withDefaults(), client: &http.Client{Timeout: 10 * time.Second},
		mtn: momo, airtel: am, pawapay: pp, rules: rules, journal: journal, logger: logger}, nil
}

func (p *Portal) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /_mbongo/auth/github", p.start)
	mux.HandleFunc("GET "+callbackPath, p.callback)
	mux.HandleFunc("POST /_mbongo/auth/logout", p.logout)
	mux.HandleFunc("GET /_mbongo/auth/me", p.me)
	mux.HandleFunc("GET "+accountPath+"{$}", p.account)
	p.workspaceRoutes(mux)
}

func (p *Portal) Prune(ctx context.Context) error {
	now := p.clock.Now()
	if _, err := p.db.ExecContext(ctx, "DELETE FROM portal_sessions WHERE expires_at <= ?", now.Unix()); err != nil {
		return err
	}
	_, err := p.db.ExecContext(ctx, "DELETE FROM portal_creations WHERE at <= ?", now.Add(-ipWindow).Unix())
	return err
}

func (p *Portal) start(w http.ResponseWriter, r *http.Request) {
	state, verifier := random(), random()
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Value: state + "." + verifier, Path: "/",
		MaxAge: int(stateLife.Seconds()), HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	challenge := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"client_id":             {p.cfg.ClientID},
		"redirect_uri":          {ui.BaseURL(r) + callbackPath},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, p.cfg.AuthorizeURL+"?"+q.Encode(), http.StatusFound)
}

func (p *Portal) callback(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: stateCookie, Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	c, err := r.Cookie(stateCookie)
	state, verifier, _ := strings.Cut(valueOf(c, err), ".")
	got := r.URL.Query().Get("state")
	if state == "" || subtle.ConstantTimeCompare([]byte(state), []byte(got)) != 1 {
		p.fail(w, r, http.StatusBadRequest, "state mismatch", nil)
		return
	}
	if r.URL.Query().Get("error") == "access_denied" {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	token, err := p.exchange(r, r.URL.Query().Get("code"), verifier)
	if err != nil {
		p.fail(w, r, http.StatusBadGateway, "token exchange", err)
		return
	}
	gh, err := p.githubUser(r.Context(), token)
	if err != nil {
		p.fail(w, r, http.StatusBadGateway, "github user", err)
		return
	}
	session, err := p.signIn(r.Context(), gh.ID, gh.Login)
	if err != nil {
		p.fail(w, r, http.StatusInternalServerError, "sign in", err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: session, Path: "/", MaxAge: int(sessionLife.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, accountPath, http.StatusFound)
}

func (p *Portal) exchange(r *http.Request, code, verifier string) (string, error) {
	form := url.Values{
		"client_id":     {p.cfg.ClientID},
		"client_secret": {p.cfg.ClientSecret},
		"code":          {code},
		"redirect_uri":  {ui.BaseURL(r) + callbackPath},
		"code_verifier": {verifier},
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, p.cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	var body struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := p.do(req, &body); err != nil {
		return "", err
	}
	if body.AccessToken == "" {
		return "", errors.New("no access token: " + body.Error)
	}
	return body.AccessToken, nil
}

type githubUser struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

func (p *Portal) githubUser(ctx context.Context, token string) (githubUser, error) {
	var u githubUser
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.UserURL, nil)
	if err != nil {
		return u, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if err := p.do(req, &u); err != nil {
		return u, err
	}
	if u.ID == 0 || u.Login == "" {
		return u, errors.New("github answered without an id or login")
	}
	return u, nil
}

func (p *Portal) do(req *http.Request, into any) error {
	req.Header.Set("User-Agent", "mbongo")
	res, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return errors.New(req.URL.Host + " answered " + res.Status)
	}
	return json.NewDecoder(res.Body).Decode(into)
}

// signIn records the GitHub account and opens a new session; the cookie holds the token, the
// table only its hash.
func (p *Portal) signIn(ctx context.Context, githubID int64, login string) (string, error) {
	now := p.clock.Now()
	var userID int64
	err := p.db.QueryRowContext(ctx, `INSERT INTO portal_users (github_id, login, created_at, seen_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (github_id) DO UPDATE SET login = excluded.login, seen_at = excluded.seen_at
		RETURNING id`, githubID, login, now.Unix(), now.Unix()).Scan(&userID)
	if err != nil {
		return "", err
	}
	token := random()
	_, err = p.db.ExecContext(ctx, "INSERT INTO portal_sessions (hash, user_id, expires_at) VALUES (?, ?, ?)",
		hash(token), userID, now.Add(sessionLife).Unix())
	return token, err
}

func (p *Portal) User(r *http.Request) (User, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return User{}, false
	}
	var u User
	err = p.db.QueryRowContext(r.Context(), `SELECT u.id, u.login FROM portal_sessions s JOIN portal_users u ON u.id = s.user_id
		WHERE s.hash = ? AND s.expires_at > ?`, hash(c.Value), p.clock.Now().Unix()).Scan(&u.ID, &u.Login)
	return u, err == nil
}

func (p *Portal) logout(w http.ResponseWriter, r *http.Request) {
	if crossSite.Check(r) != nil {
		http.Error(w, "cross-site sign-out refused", http.StatusForbidden)
		return
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		if _, err := p.db.ExecContext(r.Context(), "DELETE FROM portal_sessions WHERE hash = ?", hash(c.Value)); err != nil {
			p.logger.Error("sign out", "err", err)
		}
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (p *Portal) me(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	u, ok := p.User(r)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"login": u.Login})
}

func (p *Portal) account(w http.ResponseWriter, r *http.Request) {
	u, ok := p.User(r)
	if !ok {
		http.Redirect(w, r, "/_mbongo/auth/github", http.StatusFound)
		return
	}
	p.showWorkspace(w, r, u, http.StatusOK, i18n.Phrase{})
}

func (p *Portal) fail(w http.ResponseWriter, r *http.Request, status int, what string, err error) {
	p.logger.Warn("github sign-in failed", "step", what, "err", err)
	p.render(w, r, status, workspace{Failed: true})
}

func (p *Portal) render(w http.ResponseWriter, r *http.Request, status int, data any) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex")
	w.WriteHeader(status)
	_ = accountPages[i18n.FromRequest(r)].Execute(w, data)
}

// crossSite reads Sec-Fetch-Site, then Origin: with no-referrer pages, browsers send Origin: null.
var crossSite = http.NewCrossOriginProtection()

func valueOf(c *http.Cookie, err error) string {
	if err != nil {
		return ""
	}
	return c.Value
}

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
