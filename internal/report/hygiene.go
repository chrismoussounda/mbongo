package report

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// rateLimitWait is how long to wait after a 429; MTN's answer says one second.
const rateLimitWait = time.Second

// hygiene holds the checks on how the client uses the API, kept to what the operators state.
func hygiene(_ context.Context, t *traffic, _ Ledger) ([]Finding, error) {
	var found []Finding
	for _, f := range []func(*traffic) (Finding, bool){rateLimitIgnored, callbacksFailing} {
		if finding, ok := f(t); ok {
			found = append(found, finding)
		}
	}
	return found, nil
}

// rateLimitIgnored finds calls sent right after a 429.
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
		Message: fmt.Sprintf("%d calls came less than %s after a 429 Too Many Requests. Back off before trying again.",
			len(hurried), human(rateLimitWait))}, true
}

// callbacksFailing finds callbacks the client's endpoint did not take.
func callbacksFailing(t *traffic) (Finding, bool) {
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
	why := fmt.Sprintf("HTTP %d", first.HTTPStatus)
	if first.Error != "" {
		why = first.Error
	}
	return Finding{Check: "callback_failing", Group: Hygiene, Severity: Error, Reference: first.Reference,
		Message: fmt.Sprintf("%d of %d callbacks were not taken by the endpoint (first, for %s: %s). A callback is sent once and never retried.",
			len(failed), len(t.callbacks), first.Reference, why)}, true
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
