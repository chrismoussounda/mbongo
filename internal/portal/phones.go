package portal

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/pawapay"
	"github.com/chrismoussounda/mbongo/internal/phone"
	"github.com/chrismoussounda/mbongo/internal/report"
)

type ownClient struct {
	operator, id string
	off          bool
	lastToken    time.Time
}

type phoneLink struct {
	Operator, Number, URL string
	op                    string
}

func (p *Portal) clients(ctx context.Context, u User) ([]ownClient, error) {
	rows, err := p.db.QueryContext(ctx, "SELECT operator, ref FROM portal_clients WHERE user_id = ? ORDER BY rowid", u.ID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var refs []ownClient
	for rows.Next() {
		var c ownClient
		if err := rows.Scan(&c.operator, &c.id); err != nil {
			return nil, err
		}
		refs = append(refs, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []ownClient
	for _, c := range refs {
		if c.operator == "pawapay" {
			a, err := p.pawapay.Account(ctx, c.id)
			if err != nil {
				return nil, err
			}
			out = append(out, ownClient{c.operator, c.id, a.Off, a.LastUsed})
			continue
		}
		if c.operator != "mtn" {
			a, err := p.airtel.App(ctx, c.id)
			if err != nil {
				return nil, err
			}
			out = append(out, ownClient{c.operator, c.id, a.Off, a.LastToken})
			continue
		}
		users, err := p.mtn.APIUsers(ctx, c.id)
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			out = append(out, ownClient{"mtn", u.ID, u.Off, u.LastToken})
		}
	}
	return out, nil
}

func (p *Portal) phones(ctx context.Context, u User) ([]phoneLink, error) {
	clients, err := p.clients(ctx, u)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var links []phoneLink
	for _, c := range clients {
		used, err := p.numbers(ctx, c)
		if err != nil {
			return nil, err
		}
		for _, n := range used {
			op := string(n.Operator)
			if key := op + " " + n.Phone; !seen[key] {
				seen[key] = true
				links = append(links, phoneLink{operatorName(op), n.Phone, "/_mbongo/phone/" + op + "/" + url.PathEscape(n.Phone), op})
			}
		}
	}
	return links, nil
}

// numbers are the phones a client's payments went to; a pawaPay account's reach both operators.
func (p *Portal) numbers(ctx context.Context, c ownClient) ([]pawapay.Number, error) {
	if c.operator == "pawapay" {
		return p.pawapay.Numbers(ctx, c.id)
	}
	list := p.airtel.Numbers
	if c.operator == "mtn" {
		list = p.mtn.Numbers
	}
	used, err := list(ctx, c.id)
	var out []pawapay.Number
	for _, n := range used {
		out = append(out, pawapay.Number{Operator: bank.Operator(c.operator), Phone: n})
	}
	return out, err
}

func (p *Portal) Merchants(ctx context.Context, workspace int64) (map[int64]bool, error) {
	clients, err := p.clients(ctx, User{ID: workspace})
	if err != nil {
		return nil, err
	}
	mine := map[int64]bool{}
	for _, c := range clients {
		var wallets []bank.Account
		switch c.operator {
		case "pawapay":
			wallets, err = p.pawapay.Balances(ctx, c.id)
		case "mtn":
			var a bank.Account
			a, err = p.mtn.Account(ctx, c.id)
			wallets = []bank.Account{a}
		default:
			var a bank.Account
			a, err = p.airtel.Account(ctx, c.id)
			wallets = []bank.Account{a}
		}
		if err != nil {
			return nil, err
		}
		for _, a := range wallets {
			mine[a.ID] = true
		}
	}
	return mine, nil
}

// SeesPhone lets a visitor open a phone holding a number one of their clients has used.
func (p *Portal) SeesPhone(r *http.Request, sims []phone.SIM) bool {
	u, ok := p.User(r)
	if !ok {
		return false
	}
	links, err := p.phones(r.Context(), u)
	if err != nil {
		p.logger.Error("portal phones", "err", err)
		return false
	}
	for _, l := range links {
		for _, s := range sims {
			if l.op == string(s.Operator) && l.Number == s.Number {
				return true
			}
		}
	}
	return false
}

func (p *Portal) Phones(r *http.Request) ([]phone.SIM, bool) {
	u, ok := p.User(r)
	if !ok {
		return nil, false
	}
	links, err := p.phones(r.Context(), u)
	if err != nil {
		p.logger.Error("portal phones", "err", err)
		return nil, false
	}
	sims := make([]phone.SIM, len(links))
	for i, l := range links {
		sims[i] = phone.SIM{Operator: bank.Operator(l.op), Number: l.Number}
	}
	return sims, true
}

func (p *Portal) Clients(r *http.Request) ([]report.Scope, bool) {
	u, ok := p.User(r)
	if !ok {
		return nil, false
	}
	clients, err := p.clients(r.Context(), u)
	if err != nil {
		p.logger.Error("portal clients", "err", err)
		return nil, false
	}
	scopes := make([]report.Scope, len(clients))
	for i, c := range clients {
		scopes[i] = report.Scope{Operator: c.operator, Client: c.id}
	}
	return scopes, true
}

func (p *Portal) SeesClient(r *http.Request, operator, client string) bool {
	u, ok := p.User(r)
	if !ok {
		return false
	}
	owner, ok := p.ownerOf(r.Context(), operator, client)
	return ok && owner == u.ID
}

func (p *Portal) Refuse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, accountPath, http.StatusSeeOther)
}
