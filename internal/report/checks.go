package report

import (
	"context"
	"time"

	"github.com/chrismoussounda/mbongo/internal/i18n"
)

// Severities: an error loses or double-moves money, or leaves it unaccounted for; a warning is
// a practice that will cause one sooner or later.
const (
	Error   = "error"
	Warning = "warning"
)

const (
	DoubleMoney = "double-money"
	Trust       = "trust"
	Refunds     = "refunds"
	Hygiene     = "api-hygiene"
)

// Refused is a creation the operator turned down at once: no payment exists.
const Refused = "refused"

type Finding struct {
	Check     string  `json:"check"`
	Group     string  `json:"group"`
	Severity  string  `json:"severity"`
	Reference string  `json:"reference,omitempty"`
	Message   string  `json:"message"`
	Calls     []int64 `json:"calls,omitempty"`
	// Text is Message before translation, for the page; the JSON keeps the English.
	Text i18n.Phrase `json:"-"`
}

type Target struct {
	Reference string
	Operation string
	Amount    string
	Currency  string
}

// Ledger is what an operator knows about a client's payments that the calls don't show.
type Ledger interface {
	// Outcome is "" when there is no such payment.
	Outcome(ctx context.Context, client, reference, operation string) (string, error)
	RefundTarget(ctx context.Context, client, refundOf string) (t Target, found bool, err error)
	ClientName(ctx context.Context, client string) (string, error)
}

type ClientReport struct {
	Run       int64     `json:"run"`
	Operator  string    `json:"operator"`
	Client    string    `json:"client"`
	Name      string    `json:"name,omitempty"`
	Calls     int       `json:"calls"`
	Callbacks int       `json:"callbacks"`
	Errors    int       `json:"errors"`
	Warnings  int       `json:"warnings"`
	Findings  []Finding `json:"findings"`
}

var (
	collections = map[string]bool{"requesttopay": true, "collection": true, "cashout": true}
	payouts     = map[string]bool{"transfer": true, "deposit": true, "cashin": true, "disbursement": true, "payout": true}
	// statuses are the calls that ask for one payment's status: pawaPay has one per kind of payment.
	statuses = map[string]bool{"status": true, "payoutstatus": true, "refundstatus": true}
)

func creates(op string) bool { return collections[op] || payouts[op] || op == "refund" }

// direction tells collections from payouts; pawaPay's deposit is a collection, MTN's a payout.
func direction(operator, op string) string {
	switch {
	case operator == "pawapay" && op == "deposit", collections[op]:
		return "collection"
	case payouts[op]:
		return "payout"
	}
	return op
}

type payment struct {
	key       string
	reference string
	operation string
	creations []Call
	statuses  []Call
	callbacks []Callback
	final     string
}

func (p *payment) first() Call { return p.creations[0] }

// learned is what the client knew of the payment at a time: the last outcome the answer that
// started it, a status call or a delivered callback told it.
func (p *payment) learned(at time.Time) string {
	var (
		known string
		when  time.Time
	)
	if first := p.first(); first.Status == 200 && !first.At.After(at) {
		switch first.Outcome {
		case Pending, Successful, Failed:
			known, when = first.Outcome, first.At
		case Refused:
			if p.final != "" {
				known, when = Failed, first.At
			}
		}
	}
	for _, c := range p.statuses {
		if c.Status == 200 && c.Outcome != "" && !c.At.After(at) && !c.At.Before(when) {
			known, when = c.Outcome, c.At
		}
	}
	for _, cb := range p.callbacks {
		if delivered(cb) && !cb.At.After(at) && !cb.At.Before(when) {
			known, when = cb.Outcome, cb.At
		}
	}
	return known
}

func delivered(cb Callback) bool {
	return cb.Error == "" && cb.HTTPStatus >= 200 && cb.HTTPStatus < 300
}

// family keeps apart the payments an operator numbers separately: Airtel's disbursements
// and refunds have ids of their own, as pawaPay's deposits, payouts and refunds do.
func family(operator string, c Call) string {
	if operator == "pawapay" {
		return pawapayFamilies[c.Operation]
	}
	if operator != "airtel" {
		return ""
	}
	switch {
	case c.Operation == "disbursement" || (c.Operation == "status" && len(c.Path) > len(disbursementPath) &&
		c.Path[:len(disbursementPath)] == disbursementPath):
		return "disbursement"
	case c.Operation == "refund":
		return "refund"
	}
	return "payment"
}

const disbursementPath = "/standard/v1/disbursements/"

var pawapayFamilies = map[string]string{"deposit": "deposit", "status": "deposit", "payout": "payout",
	"payoutstatus": "payout", "refund": "refund", "refundstatus": "refund"}

type traffic struct {
	operator, client string
	now              time.Time
	calls            []Call
	callbacks        []Callback
	payments         map[string]*payment
	order            []*payment
}

func keyOf(operator string, c Call) string { return family(operator, c) + "|" + c.Reference }

// Build lists clients in the order they first called.
func (rec *Recorder) Build(ctx context.Context, run int64, ledgers map[string]Ledger) ([]ClientReport, error) {
	calls, err := rec.Calls(ctx, run)
	if err != nil {
		return nil, err
	}
	cbs, err := rec.Callbacks(ctx, run)
	if err != nil {
		return nil, err
	}
	var (
		all   []*traffic
		byKey = map[string]*traffic{}
	)
	get := func(operator, client string) *traffic {
		k := operator + "|" + client
		if t, ok := byKey[k]; ok {
			return t
		}
		t := &traffic{operator: operator, client: client, now: rec.clock.Now(), payments: map[string]*payment{}}
		byKey[k] = t
		all = append(all, t)
		return t
	}
	for _, c := range calls {
		if c.Client != "" {
			get(c.Operator, c.Client).calls = append(get(c.Operator, c.Client).calls, c)
		}
	}
	for _, cb := range cbs {
		t := get(cb.Operator, cb.Client)
		t.callbacks = append(t.callbacks, cb)
	}
	reports := make([]ClientReport, 0, len(all))
	for _, t := range all {
		if err := t.sort(ctx, ledgers[t.operator]); err != nil {
			return nil, err
		}
		r := ClientReport{Run: run, Operator: t.operator, Client: t.client, Calls: len(t.calls),
			Callbacks: len(t.callbacks), Findings: []Finding{}}
		if l := ledgers[t.operator]; l != nil {
			if r.Name, err = l.ClientName(ctx, t.client); err != nil {
				return nil, err
			}
		}
		for _, check := range checks {
			found, err := check(ctx, t, ledgers[t.operator])
			if err != nil {
				return nil, err
			}
			r.Findings = append(r.Findings, found...)
		}
		for i, f := range r.Findings {
			r.Findings[i].Message = f.Text.String()
			if f.Severity == Error {
				r.Errors++
			} else {
				r.Warnings++
			}
		}
		reports = append(reports, r)
	}
	return reports, nil
}

func (t *traffic) sort(ctx context.Context, ledger Ledger) error {
	for _, c := range t.calls {
		if c.Reference == "" || (!creates(c.Operation) && !statuses[c.Operation]) {
			continue
		}
		k := keyOf(t.operator, c)
		p, ok := t.payments[k]
		if !ok {
			if !creates(c.Operation) {
				continue
			}
			p = &payment{key: k, reference: c.Reference, operation: c.Operation}
			t.payments[k] = p
			t.order = append(t.order, p)
		}
		if creates(c.Operation) {
			p.creations = append(p.creations, c)
		} else {
			p.statuses = append(p.statuses, c)
		}
	}
	for _, cb := range t.callbacks {
		if p, ok := t.payments[keyOf(t.operator, Call{Operation: cb.Operation, Reference: cb.Reference})]; ok {
			p.callbacks = append(p.callbacks, cb)
		}
	}
	if ledger == nil {
		return nil
	}
	for _, p := range t.order {
		final, err := ledger.Outcome(ctx, t.client, p.reference, p.operation)
		if err != nil {
			return err
		}
		p.final = final
	}
	return nil
}

type check func(ctx context.Context, t *traffic, ledger Ledger) ([]Finding, error)

var checks = []check{doubleMoney, trust, refunds, hygiene}

func ids(calls ...Call) []int64 {
	out := make([]int64, len(calls))
	for i, c := range calls {
		out[i] = c.ID
	}
	return out
}
