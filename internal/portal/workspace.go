package portal

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/chrismoussounda/mbongo/internal/airtel"
	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/i18n"
	"github.com/chrismoussounda/mbongo/internal/money"
	"github.com/chrismoussounda/mbongo/internal/mtn"
	"github.com/chrismoussounda/mbongo/internal/pawapay"
	"github.com/chrismoussounda/mbongo/internal/ui"
)

type subscription struct {
	Product, Key string
	Users        []apiUser
}

type apiUser struct {
	mtn.APIUser
	Balance string
}

type app struct {
	airtel.App
	Balance string
}

type pawaAccount struct {
	pawapay.Account
	Wallets []pawaWallet
}

type pawaWallet struct {
	Provider, Label, Balance string
}

type workspace struct {
	Login, Base string
	Failed      bool
	// NewToken is only set on the answer that created it: the token is shown once.
	NewToken     string
	TokenCreated time.Time
	Problem      i18n.Phrase
	MTN          []subscription
	Airtel       []app
	PawaPay      []pawaAccount
	Clients      []option
	Rules        []rule
	Reports      []clientReport
	Phones       []phoneLink
}

func (p *Portal) workspaceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /_mbongo/account/mtn/subscriptions", p.signedIn(p.subscribe))
	mux.HandleFunc("POST /_mbongo/account/mtn/api-users", p.signedIn(p.addAPIUser))
	mux.HandleFunc("POST /_mbongo/account/airtel/apps", p.signedIn(p.addApp))
	mux.HandleFunc("POST /_mbongo/account/pawapay/accounts", p.signedIn(p.addPawapayAccount))
	mux.HandleFunc("POST /_mbongo/account/token", p.signedIn(p.newToken))
	mux.HandleFunc("POST /_mbongo/account/fund", p.signedIn(p.fund))
	mux.HandleFunc("POST /_mbongo/account/auto-approve", p.signedIn(p.autoApprove))
	mux.HandleFunc("POST /_mbongo/account/rules", p.signedIn(p.addRule))
	mux.HandleFunc("POST /_mbongo/account/rules/remove", p.signedIn(p.removeRule))
	mux.HandleFunc("POST /_mbongo/account/runs", p.signedIn(p.newRun))
	mux.HandleFunc("POST /_mbongo/account/turn-on", p.signedIn(p.turnOn))
}

// signedIn also refuses forms posted from another site; the Lax cookie already stops most.
func (p *Portal) signedIn(next func(http.ResponseWriter, *http.Request, User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if crossSite.Check(r) != nil {
			http.Error(w, "cross-site form refused", http.StatusForbidden)
			return
		}
		u, ok := p.User(r)
		if !ok {
			http.Redirect(w, r, "/_mbongo/auth/github", http.StatusSeeOther)
			return
		}
		next(w, r, u)
	}
}

func (p *Portal) workspace(ctx context.Context, u User) (workspace, error) {
	ws := workspace{Login: u.Login}
	rows, err := p.db.QueryContext(ctx, `SELECT operator, product, ref FROM portal_clients WHERE user_id = ? ORDER BY rowid`, u.ID)
	if err != nil {
		return ws, err
	}
	defer func() { _ = rows.Close() }()
	type client struct{ operator, product, ref string }
	var clients []client
	for rows.Next() {
		var c client
		if err := rows.Scan(&c.operator, &c.product, &c.ref); err != nil {
			return ws, err
		}
		clients = append(clients, c)
	}
	if err := rows.Err(); err != nil {
		return ws, err
	}
	var created int64
	err = p.db.QueryRowContext(ctx, "SELECT created_at FROM portal_tokens WHERE user_id = ?", u.ID).Scan(&created)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ws, err
	}
	if created > 0 {
		ws.TokenCreated = time.Unix(created, 0).UTC()
	}
	for _, product := range []string{"collection", "disbursement"} {
		ws.MTN = append(ws.MTN, subscription{Product: product})
	}
	for _, c := range clients {
		switch c.operator {
		case "mtn":
			users, err := p.mtn.APIUsers(ctx, c.ref)
			if err != nil {
				return ws, err
			}
			var withBalance []apiUser
			for _, u := range users {
				a, err := p.mtn.Account(ctx, u.ID)
				if err != nil {
					return ws, err
				}
				withBalance = append(withBalance, apiUser{u, balance(a)})
			}
			for i := range ws.MTN {
				if ws.MTN[i].Product == c.product {
					ws.MTN[i].Key, ws.MTN[i].Users = c.ref, withBalance
				}
			}
		case "airtel":
			a, err := p.airtel.App(ctx, c.ref)
			if err != nil {
				return ws, err
			}
			wallet, err := p.airtel.Account(ctx, c.ref)
			if err != nil {
				return ws, err
			}
			ws.Airtel = append(ws.Airtel, app{a, balance(wallet)})
		case "pawapay":
			a, err := p.pawapay.Account(ctx, c.ref)
			if err != nil {
				return ws, err
			}
			wallets, err := p.pawapay.Balances(ctx, c.ref)
			if err != nil {
				return ws, err
			}
			pa := pawaAccount{Account: a}
			for _, w := range wallets {
				pa.Wallets = append(pa.Wallets, pawaWallet{pawapay.ProviderCode(w.Operator), operatorName(string(w.Operator)), balance(w)})
			}
			ws.PawaPay = append(ws.PawaPay, pa)
		}
	}
	ws.Clients = clientOptions(ws)
	if ws.Rules, err = p.ownRules(ctx, ws); err != nil {
		return ws, err
	}
	if ws.Reports, err = p.reports(ctx, ws); err != nil {
		return ws, err
	}
	ws.Phones, err = p.phones(ctx, u)
	return ws, err
}

func (p *Portal) subscriptionKey(ctx context.Context, u User, product string) (string, error) {
	var key string
	err := p.db.QueryRowContext(ctx, `SELECT ref FROM portal_clients WHERE user_id = ? AND operator = 'mtn' AND product = ?`,
		u.ID, product).Scan(&key)
	return key, err
}

func (p *Portal) subscribe(w http.ResponseWriter, r *http.Request, u User) {
	product := r.PostFormValue("product")
	if _, err := p.subscriptionKey(r.Context(), u, product); err == nil {
		back(w, r, "mtn")
		return
	}
	// One partner per workspace, so its payouts can refund its own collections.
	key, err := p.mtn.CreateSubscription(r.Context(), product, "portal-"+strconv.FormatInt(u.ID, 10))
	if err != nil {
		p.formError(w, r, u, i18n.P("Choose collection or disbursement."))
		return
	}
	p.own(w, r, u, "mtn", product, key)
}

func (p *Portal) addAPIUser(w http.ResponseWriter, r *http.Request, u User) {
	host, ok := callbackHost(r.PostFormValue("callbackHost"))
	if !ok {
		p.formError(w, r, u, i18n.P("Give a callback host, such as app.example.com, or a URL on it."))
		return
	}
	key, err := p.subscriptionKey(r.Context(), u, r.PostFormValue("product"))
	if err != nil {
		p.formError(w, r, u, i18n.P("Get a key for that product first."))
		return
	}
	if !p.limited(w, r, u) {
		return
	}
	defer p.creating.Unlock()
	if _, _, err := p.mtn.CreateAPIUser(r.Context(), key, host, mtn.MTNCongo); err != nil {
		p.internal(w, err)
		return
	}
	back(w, r, "mtn")
}

func (p *Portal) addApp(w http.ResponseWriter, r *http.Request, u User) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	callback := strings.TrimSpace(r.PostFormValue("callbackUrl"))
	if name == "" {
		p.formError(w, r, u, i18n.P("Give the app a name."))
		return
	}
	if callback != "" {
		if c, err := url.Parse(callback); err != nil || (c.Scheme != "https" && c.Scheme != "http") || !validHost(c.Hostname()) {
			p.formError(w, r, u, i18n.P("Give a full callback URL, such as https://app.example.com/airtel/callback."))
			return
		}
	}
	if !p.limited(w, r, u) {
		return
	}
	defer p.creating.Unlock()
	app, err := p.airtel.CreateApp(r.Context(), airtel.App{Name: name, CallbackURL: callback})
	if err != nil {
		p.internal(w, err)
		return
	}
	p.own(w, r, u, "airtel", "", app.ClientID)
}

func (p *Portal) addPawapayAccount(w http.ResponseWriter, r *http.Request, u User) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	callback := strings.TrimSpace(r.PostFormValue("callbackUrl"))
	if name == "" {
		p.formError(w, r, u, i18n.P("Give the account a name."))
		return
	}
	if callback != "" {
		if c, err := url.Parse(callback); err != nil || (c.Scheme != "https" && c.Scheme != "http") || !validHost(c.Hostname()) {
			p.formError(w, r, u, i18n.P("Give a full callback URL, such as https://app.example.com/pawapay/callback."))
			return
		}
	}
	if !p.limited(w, r, u) {
		return
	}
	defer p.creating.Unlock()
	a, err := p.pawapay.CreateAccount(r.Context(), pawapay.Account{Name: name, CallbackURL: callback,
		SignedCallbacks: r.PostFormValue("signedCallbacks") == "on"})
	if err != nil {
		p.internal(w, err)
		return
	}
	p.own(w, r, u, "pawapay", "", a.ID)
}

func (p *Portal) newToken(w http.ResponseWriter, r *http.Request, u User) {
	token := "mbongo_" + random()
	if _, err := p.db.ExecContext(r.Context(), `INSERT INTO portal_tokens (user_id, hash, created_at) VALUES (?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET hash = excluded.hash, created_at = excluded.created_at`,
		u.ID, hash(token), p.clock.Now().Unix()); err != nil {
		p.internal(w, err)
		return
	}
	ws, err := p.workspace(r.Context(), u)
	if err != nil {
		p.internal(w, err)
		return
	}
	ws.Base, ws.NewToken = ui.BaseURL(r), token
	p.render(w, r, http.StatusOK, ws)
}

func (p *Portal) Owns(ctx context.Context, token, operator, client string) bool {
	owner, ok := p.ownerOf(ctx, operator, client)
	if !ok {
		return false
	}
	var one int
	return p.db.QueryRowContext(ctx, "SELECT 1 FROM portal_tokens WHERE hash = ? AND user_id = ?", hash(token), owner).Scan(&one) == nil
}

func (p *Portal) ownerOf(ctx context.Context, operator, client string) (int64, bool) {
	ref := client
	if operator == "mtn" {
		sub, err := p.mtn.SubscriptionOf(ctx, client)
		if err != nil {
			return 0, false
		}
		ref = sub
	}
	var owner int64
	err := p.db.QueryRowContext(ctx, "SELECT user_id FROM portal_clients WHERE operator = ? AND ref = ?", operator, ref).Scan(&owner)
	return owner, err == nil
}

func (p *Portal) fund(w http.ResponseWriter, r *http.Request, u User) {
	operator, client := r.PostFormValue("operator"), r.PostFormValue("client")
	if owner, ok := p.ownerOf(r.Context(), operator, client); !ok || owner != u.ID {
		p.formError(w, r, u, i18n.P("That wallet is not in your workspace."))
		return
	}
	account, add := p.airtel.Account, p.airtel.Fund
	switch operator {
	case "mtn":
		account, add = p.mtn.Account, p.mtn.Fund
	case "pawapay":
		provider := r.PostFormValue("provider")
		account = func(ctx context.Context, id string) (bank.Account, error) {
			wallets, err := p.pawapay.Balances(ctx, id)
			for _, w := range wallets {
				if pawapay.ProviderCode(w.Operator) == provider {
					return w, err
				}
			}
			if err == nil {
				err = pawapay.ErrNoProvider
			}
			return bank.Account{}, err
		}
		add = func(ctx context.Context, id string, amount int64) (bank.Account, error) {
			return p.pawapay.Fund(ctx, id, provider, amount)
		}
	}
	a, err := account(r.Context(), client)
	if errors.Is(err, pawapay.ErrNoProvider) {
		p.formError(w, r, u, i18n.P("Choose the MTN or Airtel wallet."))
		return
	}
	if err != nil {
		p.internal(w, err)
		return
	}
	amount, err := money.Parse(strings.TrimSpace(r.PostFormValue("amount")), a.Currency)
	if err != nil || amount <= 0 {
		p.formError(w, r, u, i18n.P("Give a positive amount in %s, such as 100000.", a.Currency))
		return
	}
	if _, err := add(r.Context(), client, amount); err != nil {
		p.internal(w, err)
		return
	}
	back(w, r, sectionOf(operator))
}

func (p *Portal) autoApprove(w http.ResponseWriter, r *http.Request, u User) {
	operator, client := r.PostFormValue("operator"), r.PostFormValue("client")
	if owner, ok := p.ownerOf(r.Context(), operator, client); !ok || owner != u.ID {
		p.formError(w, r, u, i18n.P("That wallet is not in your workspace."))
		return
	}
	on := r.PostFormValue("on") == "true"
	set := p.airtel.SetAutoApprove
	switch operator {
	case "mtn":
		set = p.mtn.SetAutoApprove
	case "pawapay":
		set = p.pawapay.SetAutoApprove
	}
	if err := set(r.Context(), client, on); err != nil {
		p.internal(w, err)
		return
	}
	back(w, r, sectionOf(operator))
}

func balance(a bank.Account) string {
	s, err := money.Format(a.Balance, a.Currency)
	if err != nil {
		return "?"
	}
	return s + " " + a.Currency
}

// callbackHost takes a host or a pasted URL, since MTN only keeps the host of the callback.
func callbackHost(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
			return "", false
		}
		raw = u.Hostname()
	}
	host := strings.ToLower(raw)
	return host, validHost(host)
}

// validHost accepts a DNS name with a dot (RFC 1123 labels), an IPv4 address or localhost.
func validHost(host string) bool {
	if host == "localhost" {
		return true
	}
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, c := range l {
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}

func (p *Portal) own(w http.ResponseWriter, r *http.Request, u User, operator, product, ref string) {
	if _, err := p.db.ExecContext(r.Context(), `INSERT INTO portal_clients (user_id, operator, product, ref, created_at)
		VALUES (?, ?, ?, ?, ?)`, u.ID, operator, product, ref, p.clock.Now().Unix()); err != nil {
		p.internal(w, err)
		return
	}
	back(w, r, sectionOf(operator))
}

// back returns to the account page at the section the form was in, not at its top.
func back(w http.ResponseWriter, r *http.Request, section string) {
	http.Redirect(w, r, accountPath+"#"+section, http.StatusSeeOther)
}

func sectionOf(operator string) string {
	switch operator {
	case "mtn":
		return "mtn"
	case "pawapay":
		return "pawapay"
	}
	return "airtel"
}

func operatorName(operator string) string {
	switch operator {
	case "mtn":
		return "MTN"
	case "pawapay":
		return "pawaPay"
	}
	return "Airtel"
}

func (p *Portal) showWorkspace(w http.ResponseWriter, r *http.Request, u User, status int, problem i18n.Phrase) {
	ws, err := p.workspace(r.Context(), u)
	if err != nil {
		p.internal(w, err)
		return
	}
	ws.Base, ws.Problem = ui.BaseURL(r), problem
	p.render(w, r, status, ws)
}

// limited answers the form itself, and returns false, past a limit.
// limited holds p.creating when it lets the creation go on: the caller unlocks it once done.
func (p *Portal) limited(w http.ResponseWriter, r *http.Request, u User) bool {
	p.creating.Lock()
	why, err := p.allowNew(r.Context(), u, clientIP(r))
	switch {
	case errors.Is(err, errLimit):
		p.creating.Unlock()
		p.formError(w, r, u, why)
		return false
	case err != nil:
		p.creating.Unlock()
		p.internal(w, err)
		return false
	}
	return true
}

func (p *Portal) formError(w http.ResponseWriter, r *http.Request, u User, problem i18n.Phrase) {
	p.showWorkspace(w, r, u, http.StatusBadRequest, problem)
}

func (p *Portal) internal(w http.ResponseWriter, err error) {
	p.logger.Error("portal", "err", err)
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}
