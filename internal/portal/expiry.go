package portal

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/chrismoussounda/mbongo/internal/i18n"
)

// A hosting limit of the demo, not operator behaviour.
const IdleAfter = 30 * 24 * time.Hour

// Expire switches off the keys of the workspaces' idle clients, at most once an hour. Clients
// made with the admin token never expire.
func (p *Portal) Expire(ctx context.Context) error {
	now := p.clock.Now()
	p.mu.Lock()
	if now.Sub(p.expired) < time.Hour {
		p.mu.Unlock()
		return nil
	}
	p.expired = now
	p.mu.Unlock()
	rows, err := p.db.QueryContext(ctx, "SELECT DISTINCT user_id FROM portal_clients")
	if err != nil {
		return err
	}
	var users []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		users = append(users, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	cutoff := now.Add(-IdleAfter)
	var failed []error
	for _, id := range users {
		clients, err := p.clients(ctx, User{ID: id})
		if err != nil {
			failed = append(failed, err)
			continue
		}
		for _, c := range clients {
			if c.off || !c.lastToken.Before(cutoff) {
				continue
			}
			if err := p.setOff(c.operator)(ctx, c.id, true); err != nil {
				failed = append(failed, err)
			}
		}
	}
	return errors.Join(failed...)
}

func (p *Portal) setOff(operator string) func(context.Context, string, bool) error {
	switch operator {
	case "mtn":
		return p.mtn.SetOff
	case "pawapay":
		return p.pawapay.SetOff
	}
	return p.airtel.SetOff
}

func (p *Portal) turnOn(w http.ResponseWriter, r *http.Request, u User) {
	operator, client := r.PostFormValue("operator"), r.PostFormValue("client")
	if owner, ok := p.ownerOf(r.Context(), operator, client); !ok || owner != u.ID {
		p.formError(w, r, u, i18n.P("That wallet is not in your workspace."))
		return
	}
	if err := p.setOff(operator)(r.Context(), client, false); err != nil {
		p.internal(w, err)
		return
	}
	back(w, r, sectionOf(operator))
}
