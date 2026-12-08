package portal_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestHoldsPawapayAccountsLikeTheOtherClients(t *testing.T) {
	s := newSite(t)
	ctx := context.Background()
	const here = "http://example.com"
	alice := []*http.Cookie{s.signIn()}
	if w := s.post(http.MethodPost, "/_mbongo/account/pawapay/accounts", alice, here, url.Values{"name": {""}}); w.Code != http.StatusBadRequest {
		t.Errorf("no name: %d", w.Code)
	}
	if w := s.post(http.MethodPost, "/_mbongo/account/pawapay/accounts", alice, here,
		url.Values{"name": {"Alice pay"}, "callbackUrl": {"ftp://x"}}); w.Code != http.StatusBadRequest {
		t.Errorf("bad callback: %d", w.Code)
	}
	w := s.post(http.MethodPost, "/_mbongo/account/pawapay/accounts", alice, here,
		url.Values{"name": {"Alice pay"}, "callbackUrl": {"https://alice.example/pawapay"}, "signedCallbacks": {"on"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_mbongo/account/#pawapay" {
		t.Fatalf("create: %d %s", w.Code, w.Header().Get("Location"))
	}
	page := s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String()
	m := regexp.MustCompile(`<td>Alice pay</td><td><code>([0-9a-f-]{36})</code></td><td><code>([0-9a-f]{64})</code>`).FindStringSubmatch(page)
	if m == nil || !strings.Contains(page, `<option value="pawapay `) {
		t.Fatalf("new account:\n%s", page)
	}
	id, token := m[1], m[2]
	if a, _ := s.pp.Account(ctx, id); !a.SignedCallbacks || a.CallbackURL != "https://alice.example/pawapay" {
		t.Errorf("settings %+v", a)
	}

	fund := func(who []*http.Cookie, provider string) *httptest.ResponseRecorder {
		return s.post(http.MethodPost, "/_mbongo/account/fund", who, here,
			url.Values{"operator": {"pawapay"}, "client": {id}, "provider": {provider}, "amount": {"5000"}})
	}
	if w := fund(alice, "MTN_MOMO_COG"); w.Code != http.StatusSeeOther {
		t.Fatalf("fund: %d %s", w.Code, w.Body)
	}
	if w := fund(alice, "ORANGE"); w.Code != http.StatusBadRequest {
		t.Errorf("unknown provider: %d", w.Code)
	}
	if w := s.post(http.MethodPost, "/_mbongo/account/auto-approve", alice, here,
		url.Values{"operator": {"pawapay"}, "client": {id}, "on": {"true"}}); w.Code != http.StatusSeeOther {
		t.Errorf("auto-approve: %d", w.Code)
	}
	if a, _ := s.pp.Account(ctx, id); !a.AutoApprove {
		t.Error("auto-approve not on")
	}

	mux := http.NewServeMux()
	s.pp.Routes(mux)
	api := httptest.NewServer(mux)
	t.Cleanup(api.Close)
	body, _ := json.Marshal(map[string]any{"depositId": "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a99", "amount": "100", "currency": "XAF",
		"payer": map[string]any{"type": "MMO", "accountDetails": map[string]any{"phoneNumber": "242063456789", "provider": "MTN_MOMO_COG"}}})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, api.URL+"/v2/deposits", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()

	page = s.do(http.MethodGet, "/_mbongo/account/", alice, "").Body.String()
	if !strings.Contains(page, `5100 XAF`) || !strings.Contains(page, `href="/_mbongo/phone/mtn/242063456789"`) ||
		!strings.Contains(page, `/_mbongo/report/pawapay/`+id) {
		t.Errorf("after a deposit:\n%s", page)
	}
	ws := s.post(http.MethodPost, "/_mbongo/account/token", alice, here, nil)
	if wsToken := regexp.MustCompile(`mbongo_[A-Za-z0-9_-]{43}`).FindString(ws.Body.String()); !s.p.Owns(ctx, wsToken, "pawapay", id) {
		t.Error("the workspace token does not own the account")
	}

	s.gh.id, s.gh.login = 7, "bob"
	bob := []*http.Cookie{s.signIn()}
	if w := fund(bob, "MTN_MOMO_COG"); w.Code != http.StatusBadRequest {
		t.Errorf("bob funds alice's account: %d", w.Code)
	}

	s.clock.Advance(31 * 24 * time.Hour)
	if err := s.p.Expire(ctx); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.pp.Account(ctx, id); !a.Off {
		t.Fatal("idle account still on")
	}
	if w := s.post(http.MethodPost, "/_mbongo/account/turn-on", []*http.Cookie{s.signIn()}, here,
		url.Values{"operator": {"pawapay"}, "client": {id}}); w.Code != http.StatusBadRequest {
		t.Errorf("bob turns alice's account on: %d", w.Code)
	}
	s.gh.id, s.gh.login = 42, "octocat"
	if w := s.post(http.MethodPost, "/_mbongo/account/turn-on", []*http.Cookie{s.signIn()}, here,
		url.Values{"operator": {"pawapay"}, "client": {id}}); w.Code != http.StatusSeeOther {
		t.Fatalf("turn on: %d", w.Code)
	}
	s.clock.Advance(2 * time.Hour)
	if err := s.p.Expire(ctx); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.pp.Account(ctx, id); a.Off {
		t.Error("switched off again at once")
	}
}
