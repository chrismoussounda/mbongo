package pawapay

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/clock"
	"github.com/chrismoussounda/mbongo/internal/faults"
	"github.com/chrismoussounda/mbongo/internal/report"
)

// signatureLife is how long a callback's signature holds: pawaPay sets expires to created + 60 s.
const signatureLife = 60 * time.Second

// notice is a payment whose final status is called back: a deposit, payout or refund.
type notice struct {
	kind                                   kind
	accountID, id, phone, reconcilingUntil string
	data                                   func(context.Context) (status string, body any, err error)
	markNotified                           func(context.Context) (bool, error)
}

func (s *Service) depositNotice(d deposit) notice {
	return notice{kind: depositKind, accountID: d.AccountID, id: d.ID, phone: d.Phone, reconcilingUntil: d.ReconcilingUntil,
		data: func(ctx context.Context) (string, any, error) {
			data, err := s.data(ctx, d)
			return data.Status, data, err
		},
		markNotified: func(ctx context.Context) (bool, error) { return s.store.markNotified(ctx, d.AccountID, d.ID) }}
}

func (s *Service) notify(d deposit) { s.announce(s.depositNotice(d)) }

// announce posts the payment's final status to the account's callback URL in the background.
// A callback rule can make it never come, come twice, late, or before the answer; a payment held
// IN_RECONCILIATION by an ambiguous rule calls back once that ends.
func (s *Service) announce(n notice) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	rule, _, err := s.faults.Take(ctx, "pawapay", faults.Callback, n.accountID, n.phone)
	cancel()
	if err != nil {
		s.logger.Error("callback rule", "err", err)
	}
	var wait time.Duration
	if rule.Fault == faults.CallbackLate {
		wait = rule.Delay
	}
	if until, err := time.Parse(bank.TimeLayout, n.reconcilingUntil); err == nil {
		if left := until.Sub(s.books.Clock().Now()); left > 0 {
			wait += left
		}
	}
	times := 1
	if rule.Fault == faults.CallbackTwice {
		times = 2
	}
	switch {
	case rule.Fault == faults.CallbackNever:
	case wait > 0:
		s.books.Clock().AfterFunc(wait, func() { s.later(func() { s.deliver(n, times, rule.Fault, false) }) })
	case rule.Fault == faults.CallbackBeforeAnswer:
		s.deliver(n, times, rule.Fault, false)
	default:
		s.later(func() { s.deliver(n, times, rule.Fault, false) })
	}
}

// deliver posts the callback times times if the payment is final and, unless force (a resend asked
// for by the merchant), no other call has sent it. Each sending is recorded with the fault that shaped it.
func (s *Service) deliver(n notice, times int, fault string, force bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	a, err := s.store.account(ctx, n.accountID)
	if err != nil {
		return
	}
	status, data, err := n.data(ctx)
	if err != nil || (status != "COMPLETED" && status != "FAILED") {
		return
	}
	if a.CallbackURL == "" {
		// A resend the merchant asked for shows in the report as not sent, rather than vanishing.
		if force {
			s.record(ctx, report.Callback{Operator: "pawapay", Client: n.accountID, Operation: n.kind.name, Reference: n.id,
				Outcome: seenAs(status), Error: "the account has no callback URL", At: s.books.Clock().Now()})
		}
		return
	}
	if !force {
		first, err := n.markNotified(ctx)
		if err != nil || !first {
			return
		}
	}
	body, _ := json.Marshal(data)
	budget := attemptBudget
	if fault == faults.CallbackBeforeAnswer {
		// The merchant's request waits for this attempt.
		budget = answerBudget
	}
	c := chain{n: n, key: n.kind.name + "|" + n.id, outcome: seenAs(status), body: body, fault: fault}
	c.gen = s.begin(c.key)
	s.attempt(c, 1, budget)
	// A duplicate the callback rule asked for is not retried.
	c.gen = 0
	for range times - 1 {
		s.attempt(c, 1, budget)
	}
}

const (
	attemptBudget = 45 * time.Second
	answerBudget  = 15 * time.Second
)

var retryAfter = []time.Duration{time.Minute, time.Minute, 3 * time.Minute, 5 * time.Minute,
	5 * time.Minute, 5 * time.Minute, 5 * time.Minute}

type chain struct {
	n            notice
	key, outcome string
	body         []byte
	fault        string
	gen          int64
}

type pending struct {
	gen   int64
	timer clock.Timer
}

// A resend replaces the payment's running chain.
func (s *Service) begin(key string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.chains[key]; ok && p.timer != nil {
		p.timer.Stop()
	}
	s.gen++
	s.chains[key] = &pending{gen: s.gen}
	return s.gen
}

func (s *Service) end(c chain) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.chains[c.key]; ok && p.gen == c.gen {
		delete(s.chains, c.key)
	}
}

func (s *Service) retry(c chain, try int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.chains[c.key]
	if s.closed || !ok || p.gen != c.gen {
		return
	}
	p.timer = s.books.Clock().AfterFunc(retryAfter[try-2], func() {
		s.later(func() { s.attempt(c, try, attemptBudget) })
	})
}

// WaitGroup.Go must not race Close's Wait.
func (s *Service) later(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.sends.Go(f)
	}
}

// Each attempt reads the account again, so a callback URL fixed meanwhile takes effect, and is
// signed afresh: a signature holds only 60 seconds.
func (s *Service) attempt(c chain, try int, budget time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	a, err := s.store.account(ctx, c.n.accountID)
	if err != nil || a.CallbackURL == "" {
		s.end(c)
		return
	}
	start := s.books.Clock().Now()
	header, err := s.callbackHeader(ctx, a, c.body, start)
	var code int
	if err == nil {
		code, err = s.send(ctx, a.CallbackURL, header, c.body)
	}
	cb := report.Callback{Operator: "pawapay", Client: c.n.accountID, Operation: c.n.kind.name, Reference: c.n.id,
		Outcome: c.outcome, HTTPStatus: code, Fault: c.fault, At: start,
		Millis: s.books.Clock().Now().Sub(start).Milliseconds()}
	if err != nil {
		cb.Error = err.Error()
	}
	rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
	s.record(rctx, cb)
	rcancel()
	if c.gen == 0 {
		return
	}
	// pawaPay counts only 200 as delivered (docs).
	if (err == nil && code == http.StatusOK) || try > len(retryAfter) {
		s.end(c)
		return
	}
	s.retry(c, try+1)
}

func (s *Service) record(ctx context.Context, cb report.Callback) {
	if err := s.journal.Callback(ctx, cb); err != nil {
		s.logger.Error("report", "err", err)
	}
}

// callbackHeader carries pawaPay's RFC 9421 signature when the account has signed callbacks on.
func (s *Service) callbackHeader(ctx context.Context, a Account, body []byte, at time.Time) (http.Header, error) {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	if !a.SignedCallbacks {
		return h, nil
	}
	key, err := s.store.signingKey(ctx)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(a.CallbackURL)
	if err != nil {
		return nil, err
	}
	sum := sha512.Sum512(body)
	h.Set("Content-Digest", "sha-512=:"+base64.StdEncoding.EncodeToString(sum[:])+":")
	h.Set("Signature-Date", at.UTC().Format(timeLayout))
	h.Set("Accept-Signature", `sig-pp=("@method" "@authority" "@path" "signature-date" "content-digest" "content-type");alg="ecdsa-p256-sha256"`)
	h.Set("Accept-Digest", "sha-512")
	sig, input, err := sign(key, h, u, at)
	if err != nil {
		return nil, err
	}
	h.Set("Signature-Input", "sig-pp="+input)
	h.Set("Signature", "sig-pp=:"+base64.StdEncoding.EncodeToString(sig)+":")
	return h, nil
}

// authority is the RFC 9421 @authority of u: the host in lower case, with the port only when it is
// not the scheme's default.
func authority(u *url.URL) string {
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port == "" || (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		return host
	}
	return host + ":" + port
}

// sign builds the RFC 9421 signature base of a POST to u and signs it in DER, as pawaPay does.
func sign(key *ecdsa.PrivateKey, h http.Header, u *url.URL, at time.Time) (sig []byte, params string, err error) {
	components := []string{"@method", "@authority", "@path", "signature-date", "content-digest", "content-type"}
	params = fmt.Sprintf(`("%s");alg="ecdsa-p256-sha256";keyid="%s";created=%d;expires=%d`,
		strings.Join(components, `" "`), keyID, at.Unix(), at.Add(signatureLife).Unix())
	var base strings.Builder
	for _, c := range components {
		var v string
		switch c {
		case "@method":
			v = http.MethodPost
		case "@authority":
			v = authority(u)
		case "@path":
			if v = u.EscapedPath(); v == "" {
				v = "/"
			}
		default:
			v = h.Get(c)
		}
		fmt.Fprintf(&base, "%q: %s\n", c, v)
	}
	fmt.Fprintf(&base, "\"@signature-params\": %s", params)
	digest := sha256.Sum256([]byte(base.String()))
	sig, err = ecdsa.SignASN1(rand.Reader, key, digest[:])
	return sig, params, err
}
