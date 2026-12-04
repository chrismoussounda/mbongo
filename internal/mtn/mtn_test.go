package mtn_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/clock"
	"github.com/chrismoussounda/mbongo/internal/faults"
	"github.com/chrismoussounda/mbongo/internal/mtn"
	"github.com/chrismoussounda/mbongo/internal/report"
)

var start = time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)

type callback struct {
	url  string
	body map[string]any
}

type env struct {
	t            *testing.T
	ctx          context.Context
	books        *bank.Bank
	clock        *clock.Manual
	svc          *mtn.Service
	rules        *faults.Injector
	server       *httptest.Server
	mu           sync.Mutex
	callbacks    []callback
	slowReceiver time.Duration
	receiver     int
	journal      *report.Recorder
}

func (e *env) receiverStatus() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.receiver == 0 {
		return http.StatusOK
	}
	return e.receiver
}

func setup(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, ctx: context.Background(), clock: clock.NewManual(start)}
	var err error
	e.books, err = bank.Open(e.ctx, filepath.Join(t.TempDir(), "m.db"), e.clock)
	if err != nil {
		t.Fatal(err)
	}
	e.svc, err = mtn.New(e.ctx, e.books, slog.New(slog.NewTextHandler(io.Discard, nil)),
		func(_ context.Context, url string, body []byte) (int, error) {
			var m map[string]any
			_ = json.Unmarshal(body, &m)
			time.Sleep(e.slowReceiver)
			e.mu.Lock()
			e.callbacks = append(e.callbacks, callback{url, m})
			e.mu.Unlock()
			return e.receiverStatus(), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if e.rules, err = faults.New(e.ctx, e.books.DB()); err != nil {
		t.Fatal(err)
	}
	if e.journal, err = report.New(e.ctx, e.books.DB(), e.clock, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	e.svc.WithFaults(e.rules).WithReport(e.journal)
	mux := http.NewServeMux()
	e.svc.Routes(mux)
	e.server = httptest.NewServer(mux)
	t.Cleanup(func() { e.server.Close(); _ = e.books.Close() })
	return e
}

type answer struct {
	status int
	ctype  string
	body   map[string]any
}

func (e *env) call(method, path string, headers map[string]string, body any) answer {
	e.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, sent := body.([]byte)
		if !sent {
			raw, _ = json.Marshal(body)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(e.ctx, method, e.server.URL+path, reader)
	if err != nil {
		e.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if headers["Content-Type"] == noHeader {
		req.Header.Del("Content-Type")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	a := answer{status: res.StatusCode, ctype: res.Header.Get("Content-Type")}
	_ = json.NewDecoder(res.Body).Decode(&a.body)
	return a
}

// merchant is an API user with a fresh token.
type merchant struct {
	e                  *env
	sub, user, key, at string
	environment        string
	product            string
}

func (e *env) merchant(environment string) *merchant {
	e.t.Helper()
	return e.user("collection", environment)
}

func (e *env) user(product, environment string) *merchant {
	e.t.Helper()
	return e.partnerUser("acme", product, environment)
}

func (e *env) partnerUser(partner, product, environment string) *merchant {
	e.t.Helper()
	sub, err := e.svc.CreateSubscription(e.ctx, product, partner)
	if err != nil {
		e.t.Fatal(err)
	}
	user, key, err := e.svc.CreateAPIUser(e.ctx, sub, "acme.example", environment)
	if err != nil {
		e.t.Fatal(err)
	}
	m := &merchant{e: e, sub: sub, user: user, key: key, environment: environment, product: product}
	m.at = m.token().body["access_token"].(string)
	return m
}

func (m *merchant) token() answer {
	req, _ := http.NewRequestWithContext(m.e.ctx, http.MethodPost, "http://x", nil)
	req.SetBasicAuth(m.user, m.key)
	auth := req.Header.Get("Authorization")
	return m.tokenWith(&auth)
}

// tokenWith asks for a token with this Authorization value, or none when auth is nil.
func (m *merchant) tokenWith(auth *string) answer {
	product := m.product
	if product == "" {
		product = "collection"
	}
	h := map[string]string{"Ocp-Apim-Subscription-Key": m.sub, "X-Target-Environment": m.environment}
	if auth != nil {
		h["Authorization"] = *auth
	}
	return m.e.call(http.MethodPost, "/"+product+"/token/", h, nil)
}

func (m *merchant) headers(extra map[string]string) map[string]string {
	h := map[string]string{"Authorization": "Bearer " + m.at, "Ocp-Apim-Subscription-Key": m.sub,
		"X-Target-Environment": m.environment}
	for k, v := range extra {
		h[k] = v
	}
	return h
}

const ref1 = "5b7f3e4a-1c2d-4e8f-9a0b-1c2d3e4f5a6b"

func pay(phone, amount, currency string) map[string]any {
	return map[string]any{"amount": amount, "currency": currency, "externalId": "order-7",
		"payer":        map[string]string{"partyIdType": "MSISDN", "partyId": phone},
		"payerMessage": "Commande 7", "payeeNote": "Merci"}
}

// noHeader as a header's value leaves out a header the helpers would send.
const noHeader = "\x00"

func (m *merchant) requestToPay(ref string, body any, extra map[string]string) answer {
	h := m.headers(map[string]string{"X-Reference-Id": ref})
	for k, v := range extra {
		h[k] = v
	}
	return m.e.call(http.MethodPost, "/collection/v1_0/requesttopay", h, body)
}

func (m *merchant) status(ref string) answer {
	return m.e.call(http.MethodGet, "/collection/v1_0/requesttopay/"+ref, m.headers(nil), nil)
}

func (e *env) waitCallbacks(n int) []callback {
	e.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		e.mu.Lock()
		got := append([]callback(nil), e.callbacks...)
		e.mu.Unlock()
		if len(got) >= n || time.Now().After(deadline) {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func keys(m map[string]any) string {
	var k []string
	for name := range m {
		k = append(k, name)
	}
	sort.Strings(k)
	return strings.Join(k, ",")
}

func TestSandboxProvisioning(t *testing.T) {
	e := setup(t)
	sub, _ := e.svc.CreateSubscription(e.ctx, "collection", "")
	h := map[string]string{"Ocp-Apim-Subscription-Key": sub, "X-Reference-Id": ref1}

	if a := e.call(http.MethodPost, "/v1_0/apiuser", h, map[string]string{"providerCallbackHost": "acme.example"}); a.status != 201 {
		t.Fatalf("create: %d %v", a.status, a.body)
	}
	if a := e.call(http.MethodPost, "/v1_0/apiuser", h, map[string]string{"providerCallbackHost": "acme.example"}); a.status != 409 || a.body["code"] != "RESOURCE_ALREADY_EXIST" {
		t.Fatalf("again: %d %v", a.status, a.body)
	}
	a := e.call(http.MethodGet, "/v1_0/apiuser/"+ref1, h, nil)
	if a.status != 200 || a.body["providerCallbackHost"] != "acme.example" || a.body["targetEnvironment"] != "sandbox" {
		t.Fatalf("get: %d %v", a.status, a.body)
	}
	a = e.call(http.MethodPost, "/v1_0/apiuser/"+ref1+"/apikey", h, nil)
	key, _ := a.body["apiKey"].(string)
	if a.status != 201 || key == "" {
		t.Fatalf("key: %d %v", a.status, a.body)
	}

	m := &merchant{e: e, sub: sub, user: ref1, key: key, environment: "sandbox"}
	if tok := m.token(); tok.status != 200 || tok.body["expires_in"] != float64(3600) || tok.body["token_type"] != "access_token" {
		t.Fatalf("token: %d %v", tok.status, tok.body)
	}

	other, _ := e.svc.CreateSubscription(e.ctx, "collection", "")
	if a := e.call(http.MethodGet, "/v1_0/apiuser/"+ref1, map[string]string{"Ocp-Apim-Subscription-Key": other}, nil); a.status != 404 {
		t.Fatalf("user seen through another subscription: %d", a.status)
	}
	if a := e.call(http.MethodPost, "/v1_0/apiuser", map[string]string{"Ocp-Apim-Subscription-Key": "nope", "X-Reference-Id": ref1}, nil); a.status != 401 {
		t.Fatalf("bad subscription: %d", a.status)
	}
	if a := e.call(http.MethodPost, "/v1_0/apiuser", map[string]string{"Ocp-Apim-Subscription-Key": sub, "X-Reference-Id": ref2}, []byte("{")); a.status != 200 || a.ctype != "text/html; charset=utf-8" {
		t.Fatalf("body not JSON: %d %s", a.status, a.ctype)
	}
	if a := e.call(http.MethodPost, "/v1_0/apiuser", map[string]string{"Ocp-Apim-Subscription-Key": sub, "X-Reference-Id": ref2}, nil); a.status != 500 || a.body != nil {
		t.Fatalf("no body: %d %v", a.status, a.body)
	}
	if a := e.call(http.MethodPost, "/v1_0/apiuser", map[string]string{"Ocp-Apim-Subscription-Key": sub, "X-Reference-Id": "42"}, nil); a.status != 400 || a.body != nil {
		t.Fatalf("bad reference: %d %v", a.status, a.body)
	}
}

func TestTokenRefusals(t *testing.T) {
	e := setup(t)
	m := e.merchant("sandbox")

	wrong := *m
	wrong.key = "wrong"
	if a := wrong.token(); a.status != 401 || a.body["error"] != "invalid_client" {
		t.Fatalf("wrong key: %d %v", a.status, a.body)
	}
	stranger := *m
	stranger.user = "77777777-7777-4777-8777-777777777777"
	if a := stranger.token(); a.status != 401 || a.body["error"] != "invalid_client" {
		t.Fatalf("unknown user: %d %v", a.status, a.body)
	}
	for _, c := range []struct{ user, key string }{{"nope", m.key}, {m.user, ""}} {
		odd := *m
		odd.user, odd.key = c.user, c.key
		if a := odd.token(); a.status != 500 || a.body["error"] != "login_failed" {
			t.Fatalf("user %q, key %q: %d %v", c.user, c.key, a.status, a.body)
		}
	}
	noEnv := *m
	noEnv.environment = ""
	if a := noEnv.token(); a.status != 200 {
		t.Fatalf("no environment: %d %v", a.status, a.body)
	}
	otherSub := *m
	otherSub.sub, _ = e.svc.CreateSubscription(e.ctx, "collection", "")
	if a := otherSub.token(); a.status != 401 || a.body["error"] != "invalid_client" {
		t.Fatalf("someone else's subscription: %d %v", a.status, a.body)
	}
	empty := *m
	empty.user, empty.key = "", ""
	if a := empty.token(); a.status != 500 || a.body["error"] != "login_failed" {
		t.Fatalf("empty credentials: %d %v", a.status, a.body)
	}
	if a := m.tokenWith(nil); a.status != 400 || a.body["error"] != "invalid_request" {
		t.Fatalf("no Authorization: %d %v", a.status, a.body)
	}
	for _, h := range []string{"", "Basic", "Basic Zm9v", "Bearer abc"} {
		if a := m.tokenWith(&h); a.status != 400 || a.body != nil {
			t.Fatalf("Authorization %q: %d %v", h, a.status, a.body)
		}
	}
	unknown := *m
	unknown.sub = "nope"
	if a := unknown.token(); a.status != 401 || a.body["statusCode"] != float64(401) {
		t.Fatalf("unknown subscription: %d %v", a.status, a.body)
	}
}

func TestCallsNeedAValidToken(t *testing.T) {
	e := setup(t)
	m := e.merchant("sandbox")
	if a := m.status(ref1); a.status != 404 {
		t.Fatalf("valid token: %d", a.status)
	}
	bad := *m
	bad.at = "nope"
	if a := bad.status(ref1); a.status != 401 || a.body != nil {
		t.Fatalf("bad token: %d %v", a.status, a.body)
	}
	if a := e.call(http.MethodGet, "/collection/v1_0/requesttopay/"+ref1, map[string]string{"Ocp-Apim-Subscription-Key": m.sub,
		"X-Target-Environment": "sandbox"}, nil); a.status != 401 || a.body != nil {
		t.Fatalf("no token: %d %v", a.status, a.body)
	}
	e.clock.Advance(time.Hour)
	if a := m.status(ref1); a.status != 401 {
		t.Fatalf("expired token: %d", a.status)
	}
	m.at = m.token().body["access_token"].(string)
	for _, sub := range []string{"", "nope"} {
		other := *m
		other.sub = sub
		if a := other.status(ref1); a.status != 401 || a.body["statusCode"] != float64(401) {
			t.Fatalf("subscription %q: %d %v", sub, a.status, a.body)
		}
	}
	if a := e.call(http.MethodGet, "/collection/v1_0/requesttopay/"+ref1, map[string]string{"Ocp-Apim-Subscription-Key": "nope"}, nil); a.body["statusCode"] != float64(401) {
		t.Fatalf("bad key and no token: the gateway must answer first: %v", a.body)
	}
	stranger := e.merchant("sandbox")
	borrowed := *m
	borrowed.sub = stranger.sub
	if a := borrowed.status(ref1); a.status != 401 {
		t.Fatalf("token with another merchant's key: %d", a.status)
	}
	if a := m.requestToPay(ref1, pay("46733123454", "10", "EUR"), nil); a.status != 202 {
		t.Fatalf("pay: %d %v", a.status, a.body)
	}
	h := m.headers(nil)
	delete(h, "X-Target-Environment")
	if a := e.call(http.MethodGet, "/collection/v1_0/requesttopay/"+ref1, h, nil); a.status != 404 || a.body["code"] != "RESOURCE_NOT_FOUND" {
		t.Fatalf("status without an environment: %d %v", a.status, a.body)
	}
	m.environment = "mtncongo"
	if a := m.status(ref1); a.status != 404 || a.body["code"] != "RESOURCE_NOT_FOUND" {
		t.Fatalf("status from another environment: %d %v", a.status, a.body)
	}
	if a := m.requestToPay(ref2, pay("46733123453", "10", "EUR"), nil); a.status != 500 || a.body["code"] != "NOT_ALLOWED_TARGET_ENVIRONMENT" {
		t.Fatalf("pay in another environment: %d %v", a.status, a.body)
	}
}

func TestCallsWithoutTargetEnvironment(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	d := e.user("disbursement", "sandbox")
	without := func(m *merchant, ref string) map[string]string {
		h := m.headers(map[string]string{"X-Reference-Id": ref})
		delete(h, "X-Target-Environment")
		return h
	}
	refs := []string{ref1, "6c8f4f5b-2d3e-4f90-8b1c-2d3e4f5a6b7c", "7d9a5a6c-3e4f-4a01-9c2d-3e4f5a6b7c8d",
		"8e0b6b7d-4f5a-4b12-8d3e-4f5a6b7c8d9e"}
	cases := []struct {
		name, method, path string
		m                  *merchant
		body               any
	}{
		{"requesttopay", http.MethodPost, "/collection/v1_0/requesttopay", c, pay("46733123453", "10", "EUR")},
		{"transfer", http.MethodPost, "/disbursement/v1_0/transfer", d, send("46733123453", "10", "EUR")},
		{"deposit", http.MethodPost, "/disbursement/v1_0/deposit", d, send("46733123453", "10", "EUR")},
		{"refund", http.MethodPost, "/disbursement/v1_0/refund", d, refund(ref1, "10")},
		{"account holder", http.MethodGet, "/collection/v1_0/accountholder/msisdn/46733123453/active", c, nil},
	}
	for i, tc := range cases {
		a := e.call(tc.method, tc.path, without(tc.m, refs[i%len(refs)]), tc.body)
		if a.status != 400 || a.body != nil {
			t.Errorf("%s: %d %v", tc.name, a.status, a.body)
		}
	}
	for _, m := range []*merchant{c, d} {
		a := e.call(http.MethodGet, "/"+m.product+"/v1_0/account/balance", without(m, ref1), nil)
		if a.status != 500 || a.body != nil {
			t.Errorf("%s balance: %d %v", m.product, a.status, a.body)
		}
	}
	for _, ref := range []string{"nope", strings.ToUpper(ref1)} {
		a := e.call(http.MethodGet, "/collection/v1_0/requesttopay/"+ref, without(c, ref1), nil)
		if a.status != 400 || a.body != nil {
			t.Errorf("status of %s: %d %v", ref, a.status, a.body)
		}
	}
}

func TestCallsWithAnEmptyTargetEnvironment(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	d := e.user("disbursement", "sandbox")
	if a := c.requestToPay(ref1, pay("46733123454", "10", "EUR"), nil); a.status != 202 {
		t.Fatalf("pay: %d %v", a.status, a.body)
	}
	c.environment, d.environment = "", ""
	cases := []struct {
		name, method, path string
		m                  *merchant
		body               any
	}{
		{"requesttopay", http.MethodPost, "/collection/v1_0/requesttopay", c, pay("46733123453", "10", "EUR")},
		{"transfer", http.MethodPost, "/disbursement/v1_0/transfer", d, send("46733123453", "10", "EUR")},
		{"refund", http.MethodPost, "/disbursement/v1_0/refund", d, refund(ref1, "10")},
		{"account holder", http.MethodGet, "/collection/v1_0/accountholder/msisdn/46733123453/active", c, nil},
		{"collection balance", http.MethodGet, "/collection/v1_0/account/balance", c, nil},
		{"disbursement balance", http.MethodGet, "/disbursement/v1_0/account/balance", d, nil},
		{"status", http.MethodGet, "/collection/v1_0/requesttopay/" + ref1, c, nil},
	}
	for _, tc := range cases {
		h := tc.m.headers(map[string]string{"X-Reference-Id": "6c8f4f5b-2d3e-4f90-8b1c-2d3e4f5a6b7c"})
		if a := e.call(tc.method, tc.path, h, tc.body); a.status != 400 || a.body != nil {
			t.Errorf("%s: %d %v", tc.name, a.status, a.body)
		}
	}
}

func TestSandboxPaymentSucceeds(t *testing.T) {
	e := setup(t)
	m := e.merchant("sandbox")
	a := m.requestToPay(ref1, pay("46733123453", "25.50", "EUR"), map[string]string{"X-Callback-Url": "https://acme.example/momo"})
	if a.status != 202 || a.body != nil {
		t.Fatalf("request: %d %v", a.status, a.body)
	}
	s := m.status(ref1)
	if s.status != 200 || s.body["status"] != "SUCCESSFUL" || s.body["amount"] != "25.5" ||
		s.body["externalId"] != "order-7" || s.body["financialTransactionId"] == nil || s.body["reason"] != nil {
		t.Fatalf("status: %v", s.body)
	}
	want := "amount,currency,externalId,financialTransactionId,payeeNote,payer,payerMessage,status"
	if got := keys(s.body); got != want {
		t.Fatalf("fields %s, want %s", got, want)
	}
	b := e.call(http.MethodGet, "/collection/v1_0/account/balance", m.headers(nil), nil)
	if b.status != 200 || b.body["availableBalance"] != "25.50" || b.body["currency"] != "EUR" {
		t.Fatalf("balance in the sandbox: %d %v", b.status, b.body)
	}
	got := e.waitCallbacks(1)
	if len(got) != 1 || got[0].url != "https://acme.example/momo" || got[0].body["status"] != "SUCCESSFUL" {
		t.Fatalf("callbacks: %+v", got)
	}
	if err := e.books.Check(e.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestSandboxTestNumbers(t *testing.T) {
	e := setup(t)
	m := e.merchant("sandbox")
	cases := []struct{ phone, ref, status, reason string }{
		{"46733123450", "11111111-1111-4111-8111-111111111111", "FAILED", "INTERNAL_PROCESSING_ERROR"},
		{"46733123451", "22222222-2222-4222-8222-222222222222", "FAILED", "APPROVAL_REJECTED"},
		{"46733123452", "33333333-3333-4333-8333-333333333333", "FAILED", "EXPIRED"},
		{"46733123454", "44444444-4444-4444-8444-444444444444", "CREATED", ""},
	}
	for _, c := range cases {
		if a := m.requestToPay(c.ref, pay(c.phone, "10", "EUR"), nil); a.status != 202 {
			t.Fatalf("%s: %d", c.phone, a.status)
		}
		s := m.status(c.ref)
		if s.body["status"] != c.status {
			t.Errorf("%s: status %v", c.phone, s.body["status"])
		}
		if c.reason != "" && s.body["reason"] != c.reason {
			t.Errorf("%s: reason %v", c.phone, s.body["reason"])
		}
	}

	e.clock.Advance(5 * time.Minute)
	m.at = m.token().body["access_token"].(string)
	if s := m.status(cases[3].ref); s.body["status"] != "CREATED" {
		t.Fatalf("pending number after 5 minutes: %v", s.body)
	}
}

func TestRequestToPayValidation(t *testing.T) {
	e := setup(t)
	m := e.merchant("sandbox")
	cases := []struct {
		name, ref string
		body      any
		callback  string
		status    int
		code      string
	}{
		{"reference not a UUID", "123", pay("46733123453", "10", "EUR"), "", 400, ""},
		{"JSON but not an object", ref1, "nope", "", 500, ""},
		{"no body", ref1, []byte{}, "", 500, ""},
		{"francs in the sandbox", ref1, pay("46733123453", "10", "XAF"), "", 500, "INVALID_CURRENCY"},
		{"three decimals", ref1, pay("46733123453", "10.123", "EUR"), "", 400, "VALIDATION_ERROR"},
		{"zero", ref1, pay("46733123453", "0.00", "EUR"), "", 400, ""},
		{"negative", ref1, pay("46733123453", "-5", "EUR"), "", 400, ""},
		{"not a number", ref1, pay("46733123453", "abc", "EUR"), "", 500, ""},
		{"no amount", ref1, pay("46733123453", "", "EUR"), "", 500, ""},
		{"letters in the number", ref1, pay("4673312345x", "10", "EUR"), "", 400, ""},
		{"callback elsewhere", ref1, pay("46733123453", "10", "EUR"), "https://evil.example/x", 500, "INVALID_CALLBACK_URL_HOST"},
		{"callback not a URL", ref1, pay("46733123453", "10", "EUR"), "nope", 500, ""},
		{"body over 64 KiB", ref1, map[string]any{"amount": "10", "currency": "EUR", "externalId": strings.Repeat("x", 70_000),
			"payer": map[string]string{"partyIdType": "MSISDN", "partyId": "46733123453"}}, "", 400, "VALIDATION_ERROR"},
		{"email payer", ref1, map[string]any{"amount": "10", "currency": "EUR", "externalId": "x",
			"payer": map[string]string{"partyIdType": "EMAIL", "partyId": "46733123453"}}, "", 400, ""},
	}
	for _, c := range cases {
		var extra map[string]string
		if c.callback != "" {
			extra = map[string]string{"X-Callback-Url": c.callback}
		}
		a := m.requestToPay(c.ref, c.body, extra)
		if code, _ := a.body["code"].(string); a.status != c.status || code != c.code {
			t.Errorf("%s: %d %v", c.name, a.status, a.body)
		}
	}
	for _, raw := range []string{"{", "not json"} {
		a := m.requestToPay(ref1, []byte(raw), nil)
		if a.status != 200 || a.ctype != "text/html; charset=utf-8" || a.body != nil {
			t.Errorf("body %q: %d %s", raw, a.status, a.ctype)
		}
	}
	if a := m.requestToPay(ref1, pay("46733123453", "10", "EUR"), nil); a.status != 202 {
		t.Fatalf("valid after refusals: %d", a.status)
	}
	if a := m.requestToPay(ref1, pay("46733123453", "99", "EUR"), nil); a.status != 409 || a.body["code"] != "RESOURCE_ALREADY_EXIST" {
		t.Fatalf("same reference: %d %v", a.status, a.body)
	}
	if s := m.status(ref1); s.body["amount"] != "10" {
		t.Fatalf("the duplicate changed the payment: %v", s.body)
	}
	long := pay("46733123453", "10", "EUR")
	long["payerMessage"], long["payeeNote"] = strings.Repeat("é", 161), strings.Repeat("é", 161)
	if a := m.requestToPay(ref2, long, nil); a.status != 202 {
		t.Fatalf("161-character messages: %d %v", a.status, a.body)
	}
}

func TestReferencesAreSeparatePerMerchant(t *testing.T) {
	e := setup(t)
	a, b := e.merchant("sandbox"), e.merchant("sandbox")
	_ = a.requestToPay(ref1, pay("46733123453", "10", "EUR"), nil)
	if s := b.status(ref1); s.status != 404 || s.body["code"] != "RESOURCE_NOT_FOUND" {
		t.Fatalf("another merchant sees it: %d %v", s.status, s.body)
	}
	if r := b.requestToPay(ref1, pay("46733123453", "10", "EUR"), nil); r.status != 202 {
		t.Fatalf("another merchant can't reuse the reference: %d", r.status)
	}
}

func TestCongoPaymentWaitsForThePayer(t *testing.T) {
	e := setup(t)
	m := e.merchant("mtncongo")
	if _, err := e.books.OpenCustomer(e.ctx, bank.MTN, "242061234567", "XAF", 5_000); err != nil {
		t.Fatal(err)
	}
	holder := func(phone string) any {
		return e.call(http.MethodGet, "/collection/v1_0/accountholder/msisdn/"+phone+"/active", m.headers(nil), nil).body["result"]
	}
	if holder("242061234567") != true || holder("242069999999") != false {
		t.Fatal("account holder check is wrong")
	}

	_ = m.requestToPay(ref1, pay("242061234567", "2500", "XAF"), map[string]string{"X-Callback-Url": "https://acme.example/cb"})
	if s := m.status(ref1); s.body["status"] != "PENDING" || s.body["financialTransactionId"] != nil || s.body["reason"] != nil {
		t.Fatalf("before approval: %v", s.body)
	}
	if got := e.waitCallbacks(0); len(got) != 0 {
		t.Fatalf("callback before a decision: %v", got)
	}
	if err := e.svc.Approve(e.ctx, m.user, ref1); err != nil {
		t.Fatal(err)
	}
	if s := m.status(ref1); s.body["status"] != "SUCCESSFUL" {
		t.Fatalf("after approval: %v", s.body)
	}
	if err := e.svc.Approve(e.ctx, m.user, ref1); !errors.Is(err, bank.ErrDecided) {
		t.Fatalf("approve twice: %v", err)
	}
	if got := e.waitCallbacks(2); len(got) != 1 || got[0].body["status"] != "SUCCESSFUL" {
		t.Fatalf("callbacks: %+v", got)
	}
	if b := e.call(http.MethodGet, "/collection/v1_0/account/balance", m.headers(nil), nil); b.body["availableBalance"] != "2500" || b.body["currency"] != "XAF" {
		t.Fatalf("balance: %v", b.body)
	}
}

func TestCongoFailuresUseBareReasons(t *testing.T) {
	e := setup(t)
	m := e.merchant("mtncongo")
	_, _ = e.books.OpenCustomer(e.ctx, bank.MTN, "242061234567", "XAF", 1_000)
	refs := []string{
		"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
		"cccccccc-cccc-4ccc-8ccc-cccccccccccc",
	}
	_ = m.requestToPay(refs[0], pay("242069999999", "100", "XAF"), nil)
	_ = m.requestToPay(refs[1], pay("242061234567", "2500", "XAF"), nil)
	_ = m.requestToPay(refs[2], pay("242061234567", "100", "XAF"), nil)
	_ = e.svc.Approve(e.ctx, m.user, refs[1])
	_ = e.svc.Refuse(e.ctx, m.user, refs[2])

	_, _ = e.books.OpenCustomer(e.ctx, bank.MTN, "242069999999", "XAF", 1_000)
	if a := m.requestToPay(refs[0], pay("242069999999", "100", "XAF"), nil); a.status != 409 {
		t.Fatalf("reusing the reference of a payer-not-found request: %d", a.status)
	}
	if _, err := e.books.ByPartnerRef(e.ctx, bank.MTN, m.user, refs[0]); !errors.Is(err, bank.ErrNotFound) {
		t.Fatalf("the refused duplicate left a bank transaction behind: %v", err)
	}
	want := []string{"PAYER_NOT_FOUND", "LOW_BALANCE_OR_PAYEE_LIMIT_REACHED_OR_NOT_ALLOWED", "APPROVAL_REJECTED"}
	for i, ref := range refs {
		if s := m.status(ref); s.body["status"] != "FAILED" || s.body["reason"] != want[i] {
			t.Errorf("%s: %v", want[i], s.body)
		}
	}
}

func TestExpiredTokensArePurged(t *testing.T) {
	e := setup(t)
	e.merchant("sandbox")
	e.clock.Advance(500 * time.Millisecond)
	e.merchant("sandbox")
	count := func() int {
		var n int
		if err := e.books.DB().QueryRowContext(e.ctx, "SELECT COUNT(*) FROM mtn_tokens").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	e.clock.Advance(time.Hour - time.Second)
	if err := e.svc.PurgeTokens(e.ctx); err != nil || count() != 2 {
		t.Fatalf("live tokens were purged: %d left, %v", count(), err)
	}
	// Now one token is exactly due, and the other is due half a second ago with no fraction in
	// its stored time: both must go.
	e.clock.Advance(time.Second)
	if err := e.svc.PurgeTokens(e.ctx); err != nil || count() != 0 {
		t.Fatalf("expired tokens survived: %d left, %v", count(), err)
	}
}

func TestListsTheNumbersAnAPIUserUsed(t *testing.T) {
	e := setup(t)
	mine, theirs := e.merchant("sandbox"), e.merchant("sandbox")
	_ = mine.requestToPay(ref1, pay("46733123453", "10", "EUR"), nil)
	numbers, err := e.svc.Numbers(e.ctx, mine.user)
	if err != nil || len(numbers) != 1 || numbers[0] != "46733123453" {
		t.Fatalf("%v %v", numbers, err)
	}
	if numbers, _ := e.svc.Numbers(e.ctx, theirs.user); len(numbers) != 0 {
		t.Fatalf("another API user: %v", numbers)
	}
}

func TestATokenThatOutlivesTheSwitchOffIsRefused(t *testing.T) {
	e := setup(t)
	m := e.merchant("mtncongo")
	if _, err := e.books.DB().Exec("UPDATE mtn_api_users SET off = 1 WHERE id = ?", m.user); err != nil {
		t.Fatal(err)
	}
	if a := m.e.call(http.MethodGet, "/collection/v1_0/account/balance", m.headers(nil), nil); a.status != http.StatusUnauthorized {
		t.Errorf("status = %d", a.status)
	}
}

func TestAnAPIUserSwitchedOffGetsNoToken(t *testing.T) {
	e := setup(t)
	m := e.merchant("sandbox")
	e.clock.Advance(time.Hour)
	if a := m.token(); a.status != http.StatusOK {
		t.Fatalf("token: %d", a.status)
	}
	users, _ := e.svc.APIUsers(e.ctx, m.sub)
	if len(users) != 1 || !users[0].LastToken.Equal(e.clock.Now().Truncate(time.Second)) {
		t.Fatalf("last token: %+v", users)
	}
	if err := e.svc.SetOff(e.ctx, m.user, true); err != nil {
		t.Fatal(err)
	}
	if a := m.e.call(http.MethodGet, "/collection/v1_0/account/balance", m.headers(nil), nil); a.status != http.StatusUnauthorized {
		t.Errorf("a token from before: %d", a.status)
	}
	if a := m.token(); a.status != http.StatusUnauthorized {
		t.Errorf("a new token: %d", a.status)
	}
	e.clock.Advance(time.Hour)
	if err := e.svc.SetOff(e.ctx, m.user, false); err != nil {
		t.Fatal(err)
	}
	users, _ = e.svc.APIUsers(e.ctx, m.sub)
	if users[0].Off || !users[0].LastToken.Equal(e.clock.Now().Truncate(time.Second)) {
		t.Errorf("back on: %+v", users[0])
	}
	if a := m.token(); a.status != http.StatusOK {
		t.Errorf("token once back on: %d", a.status)
	}
	if err := e.svc.SetOff(e.ctx, "nobody", true); !errors.Is(err, mtn.ErrNotFound) {
		t.Errorf("unknown user: %v", err)
	}
}

func TestASandboxAPIUserCanBeRefused(t *testing.T) {
	e := setup(t)
	e.svc.WithNewUserCheck(func(*http.Request, string) (func(), error) { return nil, errors.New("too many") })
	sub, err := e.svc.CreateSubscription(e.ctx, "collection", "")
	if err != nil {
		t.Fatal(err)
	}
	a := e.call(http.MethodPost, "/v1_0/apiuser", map[string]string{"Ocp-Apim-Subscription-Key": sub, "X-Reference-Id": ref1},
		map[string]string{"providerCallbackHost": "acme.example"})
	if a.status != http.StatusForbidden || a.body["message"] != "too many" {
		t.Fatalf("%d %v", a.status, a.body)
	}
}
