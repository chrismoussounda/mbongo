package portal

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/chrismoussounda/mbongo/internal/faults"
	"github.com/chrismoussounda/mbongo/internal/i18n"
)

// Value is "operator client".
type option struct {
	Value, Label string
}

type rule struct {
	faults.Rule
	Label string
}

func (p *Portal) Known(ctx context.Context, token string) bool {
	var one int
	return p.db.QueryRowContext(ctx, "SELECT 1 FROM portal_tokens WHERE hash = ?", hash(token)).Scan(&one) == nil
}

func clientOptions(ws workspace) []option {
	var opts []option
	for _, s := range ws.MTN {
		for _, u := range s.Users {
			opts = append(opts, option{"mtn " + u.ID, "MTN " + s.Product + " · " + u.ID})
		}
	}
	for _, a := range ws.Airtel {
		opts = append(opts, option{"airtel " + a.ClientID, "Airtel · " + a.Name})
	}
	for _, a := range ws.PawaPay {
		opts = append(opts, option{"pawapay " + a.ID, "pawaPay · " + a.Name})
	}
	return opts
}

func (p *Portal) ownRules(ctx context.Context, ws workspace) ([]rule, error) {
	all, err := p.rules.List(ctx)
	if err != nil {
		return nil, err
	}
	labels := map[string]string{}
	for _, o := range ws.Clients {
		labels[o.Value] = o.Label
	}
	var own []rule
	for _, r := range all {
		if label, ok := labels[r.Operator+" "+r.Client]; ok && r.Client != "" {
			own = append(own, rule{r, label})
		}
	}
	return own, nil
}

func (p *Portal) addRule(w http.ResponseWriter, r *http.Request, u User) {
	operator, client, _ := strings.Cut(r.PostFormValue("client"), " ")
	if owner, ok := p.ownerOf(r.Context(), operator, client); !ok || owner != u.ID {
		p.formError(w, r, u, i18n.P("That wallet is not in your workspace."))
		return
	}
	times, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("times")))
	if err != nil || times < 0 {
		p.formError(w, r, u, i18n.P("Times is a whole number: 0 keeps the rule until you remove it."))
		return
	}
	var delay time.Duration
	if raw := strings.TrimSpace(r.PostFormValue("delaySeconds")); raw != "" {
		seconds, err := strconv.ParseFloat(raw, 64)
		if err != nil || seconds < 0 {
			p.formError(w, r, u, i18n.P("The delay is a number of seconds, such as 30."))
			return
		}
		delay = time.Duration(seconds * float64(time.Second))
	}
	_, err = p.rules.Add(r.Context(), faults.Rule{Operator: operator, Client: client,
		Operation: r.PostFormValue("operation"), Phone: strings.TrimSpace(r.PostFormValue("phone")),
		Fault: r.PostFormValue("fault"), Times: times, Delay: delay})
	if bad := (faults.Invalid{}); errors.As(err, &bad) {
		p.formError(w, r, u, i18n.P("Mbongo can't apply that rule: %s.", i18n.Phrase{Msg: bad.Reason}))
		return
	}
	if err != nil {
		p.internal(w, err)
		return
	}
	back(w, r, "rules")
}

func (p *Portal) removeRule(w http.ResponseWriter, r *http.Request, u User) {
	id, _ := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	found, err := p.rules.Get(r.Context(), id)
	if err == nil {
		if owner, ok := p.ownerOf(r.Context(), found.Operator, found.Client); !ok || owner != u.ID {
			err = faults.ErrNotFound
		}
	}
	if err == nil {
		err = p.rules.Remove(r.Context(), id)
	}
	if err != nil && !errors.Is(err, faults.ErrNotFound) {
		p.internal(w, err)
		return
	}
	back(w, r, "rules")
}

func (p *Portal) Workspace(ctx context.Context, token string) (int64, bool) {
	var id int64
	err := p.db.QueryRowContext(ctx, "SELECT user_id FROM portal_tokens WHERE hash = ?", hash(token)).Scan(&id)
	return id, err == nil
}
