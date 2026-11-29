package portal

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/chrismoussounda/mbongo/internal/i18n"
)

// Hosting limits of the public demo, not operator behaviour.
const (
	MaxClients      = 10
	MaxClientsPerIP = 20
	ipWindow        = 24 * time.Hour
)

var errLimit = errors.New("portal: limit reached")

// clientIP trusts X-Forwarded-For only from a proxy on this machine or network, as Caddy is on
// the demo, and then only its rightmost address: the one the proxy added.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || !peer.IsLoopback() && !peer.IsPrivate() {
		return host
	}
	forwarded := r.Header.Values("X-Forwarded-For")
	if len(forwarded) == 0 {
		return host
	}
	hops := strings.Split(forwarded[len(forwarded)-1], ",")
	last := strings.TrimSpace(hops[len(hops)-1])
	if ap, err := netip.ParseAddrPort(last); err == nil {
		return ap.Addr().String()
	}
	if a, err := netip.ParseAddr(last); err == nil {
		return a.String()
	}
	return host
}

// allowNew refuses a new client past the limits, with the reason to show; it records the new
// one otherwise.
func (p *Portal) allowNew(ctx context.Context, u User, ip string) (i18n.Phrase, error) {
	clients, err := p.clients(ctx, u)
	if err != nil {
		return i18n.Phrase{}, err
	}
	if len(clients) >= MaxClients {
		return i18n.P("Your workspace has %d clients, the most the demo allows.", MaxClients), errLimit
	}
	var recent int
	if err := p.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM portal_creations WHERE ip = ? AND at > ?",
		ip, p.clock.Now().Add(-ipWindow).Unix()).Scan(&recent); err != nil {
		return i18n.Phrase{}, err
	}
	if recent >= MaxClientsPerIP {
		return i18n.P("%d clients were made from your network in the last day, the most the demo allows. Try again tomorrow.",
			MaxClientsPerIP), errLimit
	}
	_, err = p.db.ExecContext(ctx, "INSERT INTO portal_creations (ip, at) VALUES (?, ?)", ip, p.clock.Now().Unix())
	return i18n.Phrase{}, err
}

// NewSandboxUser holds API users a sandbox app creates through /v1_0/apiuser to the same limits.
// Once allowed, the caller calls done after creating the user.
func (p *Portal) NewSandboxUser(r *http.Request, subscription string) (done func(), err error) {
	var owner int64
	if p.db.QueryRowContext(r.Context(), "SELECT user_id FROM portal_clients WHERE operator = 'mtn' AND ref = ?",
		subscription).Scan(&owner) != nil {
		return func() {}, nil
	}
	p.creating.Lock()
	why, err := p.allowNew(r.Context(), User{ID: owner}, clientIP(r))
	if err != nil {
		p.creating.Unlock()
		if errors.Is(err, errLimit) {
			return nil, errors.New(why.String())
		}
		return nil, err
	}
	return p.creating.Unlock, nil
}
