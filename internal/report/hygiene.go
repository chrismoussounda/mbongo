package report

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/chrismoussounda/mbongo/internal/i18n"
)

// rateLimitWait is how long to wait after a 429; MTN's answer says one second.
const rateLimitWait = time.Second

// hygiene holds the checks on how the client uses the API, kept to what the operators state.
func hygiene(_ context.Context, t *traffic, _ Ledger) ([]Finding, error) {
	var found []Finding
	for _, f := range []func(*traffic) (Finding, bool){rateLimitIgnored, callbacksFailing, countryCodeSent} {
		if finding, ok := f(t); ok {
			found = append(found, finding)
		}
	}
	return found, nil
}

func rateLimitIgnored(t *traffic) (Finding, bool) {
	var hurried []Call
	for i := 1; i < len(t.calls); i++ {
		prev, c := t.calls[i-1], t.calls[i]
		if prev.Status == 429 && c.At.Sub(prev.At) < rateLimitWait {
			hurried = append(hurried, c)
		}
	}
	if len(hurried) == 0 {
		return Finding{}, false
	}
	return Finding{Check: "rate_limit_ignored", Group: Hygiene, Severity: Warning, Calls: ids(hurried...),
		Text: i18n.P("%d calls came less than %s after a 429 Too Many Requests. Back off before trying again.",
			len(hurried), human(rateLimitWait))}, true
}

func callbacksFailing(t *traffic) (Finding, bool) {
	if t.operator == "pawapay" {
		return pawapayCallbacksFailing(t)
	}
	var (
		failed []string
		first  Callback
	)
	for _, cb := range t.callbacks {
		if !delivered(cb) {
			if len(failed) == 0 {
				first = cb
			}
			failed = append(failed, cb.Reference)
		}
	}
	if len(failed) == 0 {
		return Finding{}, false
	}
	return Finding{Check: "callback_failing", Group: Hygiene, Severity: Error, Reference: first.Reference,
		Text: i18n.P("%d of %d callbacks were not taken by the endpoint (first, for %s: %s). A callback is sent once and never retried.",
			len(failed), len(t.callbacks), first.Reference, why(first))}, true
}

const pawapayRetries = 25 * time.Minute

func pawapayCallbacksFailing(t *traffic) (Finding, bool) {
	var (
		failed int
		first  Callback
		got    = map[string]bool{}
		tries  = map[string]int{}
		last   = map[string]time.Time{}
		order  []string
	)
	for _, cb := range t.callbacks {
		k := cb.Operation + "|" + cb.Reference
		if _, ok := last[k]; !ok {
			order = append(order, k)
		}
		last[k] = cb.At
		if cb.Error == "" && cb.HTTPStatus == 200 {
			got[k] = true
			continue
		}
		tries[k]++
		if failed == 0 {
			first = cb
		}
		failed++
	}
	if failed == 0 {
		return Finding{}, false
	}
	var lost, retrying []string
	for _, k := range order {
		ref := k[strings.Index(k, "|")+1:]
		switch {
		case got[k]:
		case tries[k] >= 8 || t.now.Sub(last[k]) > pawapayRetries:
			lost = append(lost, ref)
		default:
			retrying = append(retrying, ref)
		}
	}
	switch {
	case len(lost) > 0:
		return Finding{Check: "callback_failing", Group: Hygiene, Severity: Error, Reference: lost[0],
			Text: i18n.P("%d of %d callback attempts were not answered 200 (first, for %s: %s), and %s never got one through. pawaPay stops after 8 attempts over about 25 minutes: ask for the status, or resend the callback.",
				failed, len(t.callbacks), first.Reference, why(first), strings.Join(lost, ", "))}, true
	case len(retrying) > 0:
		return Finding{Check: "callback_failing", Group: Hygiene, Severity: Warning, Reference: retrying[0],
			Text: i18n.P("%d of %d callback attempts were not answered 200 (first, for %s: %s); pawaPay is still trying %s. Answer 200 at once, then do the work.",
				failed, len(t.callbacks), first.Reference, why(first), strings.Join(retrying, ", "))}, true
	}
	return Finding{Check: "callback_failing", Group: Hygiene, Severity: Warning, Reference: first.Reference,
		Text: i18n.P("%d of %d callback attempts were not answered 200 (first, for %s: %s). pawaPay tried again and got through; answer 200 at once, then do the work.",
			failed, len(t.callbacks), first.Reference, why(first))}, true
}

func why(cb Callback) string {
	if cb.Error != "" {
		return cb.Error
	}
	return fmt.Sprintf("HTTP %d", cb.HTTPStatus)
}

// Airtel Congo takes the national number and treats one sent with 242 as an unknown customer.
func countryCodeSent(t *traffic) (Finding, bool) {
	if t.operator != "airtel" {
		return Finding{}, false
	}
	var sent []Call
	for _, c := range t.calls {
		if len(c.Phone) == 12 && strings.HasPrefix(c.Phone, "242") {
			sent = append(sent, c)
		}
	}
	if len(sent) == 0 {
		return Finding{}, false
	}
	return Finding{Check: "country_code_sent", Group: Hygiene, Severity: Warning, Reference: sent[0].Reference,
		Calls: ids(sent...),
		Text: i18n.P("%s sent the number with 242 (first: %s). Airtel Congo wants the national number, without the country code: it refuses the other as an unknown customer.",
			airtelCalls(len(sent)), sent[0].Phone)}, true
}

func airtelCalls(n int) i18n.Phrase {
	if n == 1 {
		return i18n.P("1 Airtel call")
	}
	return i18n.P("%d Airtel calls", n)
}

// human writes a duration the way people say it: "1 h", "1 min 2 s", "4.5 s".
func human(d time.Duration) string {
	d = d.Round(100 * time.Millisecond)
	var parts []string
	if h := d / time.Hour; h > 0 {
		parts = append(parts, fmt.Sprintf("%d h", h))
	}
	if m := d % time.Hour / time.Minute; m > 0 {
		parts = append(parts, fmt.Sprintf("%d min", m))
	}
	if s := d % time.Minute; s > 0 || len(parts) == 0 {
		parts = append(parts, strings.TrimSuffix(strings.TrimSuffix(fmt.Sprintf("%.1f", s.Seconds()), "0"), ".")+" s")
	}
	return strings.Join(parts, " ")
}
