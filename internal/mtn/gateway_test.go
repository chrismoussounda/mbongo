package mtn_test

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestTheGatewayNamesAMissingSubscriptionKey(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	d := e.user("disbursement", "sandbox")
	routes := []struct{ method, path string }{
		{http.MethodPost, "/v1_0/apiuser"},
		{http.MethodGet, "/v1_0/apiuser/" + c.user},
		{http.MethodPost, "/v1_0/apiuser/" + c.user + "/apikey"},
		{http.MethodPost, "/collection/token/"},
		{http.MethodPost, "/disbursement/token/"},
		{http.MethodGet, "/collection/v1_0/account/balance"},
		{http.MethodGet, "/collection/v1_0/accountholder/msisdn/46733123453/active"},
		{http.MethodPost, "/collection/v1_0/requesttopay"},
		{http.MethodGet, "/collection/v1_0/requesttopay/" + ref1},
		{http.MethodPost, "/disbursement/v1_0/transfer"},
	}
	const missing = "Access denied due to missing subscription key. Make sure to include subscription key when making requests to an API."
	for _, r := range routes {
		h := d.headers(map[string]string{"X-Reference-Id": ref2})
		delete(h, "Ocp-Apim-Subscription-Key")
		if a := e.call(r.method, r.path, h, map[string]string{}); a.status != 401 || a.body["message"] != missing {
			t.Errorf("%s %s without a key: %d %v", r.method, r.path, a.status, a.body)
		}
		h["Ocp-Apim-Subscription-Key"] = ""
		if a := e.call(r.method, r.path, h, map[string]string{}); a.status != 401 || a.body["message"] == missing {
			t.Errorf("%s %s with an empty key: %d %v", r.method, r.path, a.status, a.body)
		}
	}
}

func TestAnAuthorizationThatIsNotABearerTokenIsRefused(t *testing.T) {
	e := setup(t)
	m := e.merchant("sandbox")
	for _, auth := range []string{"", "Basic dTpw", "Bearer "} {
		h := m.headers(map[string]string{"Authorization": auth})
		if a := e.call(http.MethodGet, "/collection/v1_0/requesttopay/"+ref1, h, nil); a.status != 400 || a.body != nil {
			t.Errorf("%q: %d %v", auth, a.status, a.body)
		}
	}
	h := m.headers(map[string]string{"Authorization": "Bearer nope"})
	if a := e.call(http.MethodGet, "/collection/v1_0/account/balance", h, nil); a.status != 401 {
		t.Errorf("unknown token: %d %v", a.status, a.body)
	}
}

func TestAnEnvironmentMTNDoesNotHaveIsRefused(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	if a := c.requestToPay(ref1, pay("46733123454", "10", "EUR"), nil); a.status != 202 {
		t.Fatalf("pay: %d %v", a.status, a.body)
	}
	paths := []string{"/collection/v1_0/account/balance", "/collection/v1_0/requesttopay/" + ref1,
		"/collection/v1_0/accountholder/msisdn/46733123453/active"}
	for _, env := range []string{"foo", "SANDBOX"} {
		for _, p := range paths {
			h := c.headers(map[string]string{"X-Target-Environment": env})
			if a := e.call(http.MethodGet, p, h, nil); a.status != 400 || a.body != nil {
				t.Errorf("%s %s: %d %v", env, p, a.status, a.body)
			}
		}
		h := c.headers(map[string]string{"X-Target-Environment": env, "X-Reference-Id": ref2})
		if a := e.call(http.MethodPost, "/collection/v1_0/requesttopay", h, pay("46733123453", "10", "EUR")); a.status != 400 || a.body != nil {
			t.Errorf("%s pay: %d %v", env, a.status, a.body)
		}
	}
	h := c.headers(map[string]string{"X-Target-Environment": "mtnuganda"})
	if a := e.call(http.MethodGet, "/collection/v1_0/account/balance", h, nil); a.status != 500 || a.body["code"] != "NOT_ALLOWED_TARGET_ENVIRONMENT" {
		t.Errorf("another country: %d %v", a.status, a.body)
	}
}

func TestIdsMustBeLowerCaseUUIDs(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	upper := strings.ToUpper(ref1)
	h := map[string]string{"Ocp-Apim-Subscription-Key": c.sub, "X-Reference-Id": upper}
	if a := e.call(http.MethodPost, "/v1_0/apiuser", h, map[string]string{"providerCallbackHost": "acme.example"}); a.status != 400 || a.body != nil {
		t.Errorf("api user with an upper-case id: %d %v", a.status, a.body)
	}
	for _, id := range []string{"nope", strings.ToUpper(c.user)} {
		h := map[string]string{"Ocp-Apim-Subscription-Key": c.sub}
		if a := e.call(http.MethodGet, "/v1_0/apiuser/"+id, h, nil); a.status != 400 || a.body != nil {
			t.Errorf("get api user %s: %d %v", id, a.status, a.body)
		}
		if a := e.call(http.MethodPost, "/v1_0/apiuser/"+id+"/apikey", h, nil); a.status != 400 || a.body != nil {
			t.Errorf("api key for %s: %d %v", id, a.status, a.body)
		}
	}
	if a := c.requestToPay(upper, pay("46733123453", "10", "EUR"), nil); a.status != 400 || a.body != nil {
		t.Errorf("pay with an upper-case reference: %d %v", a.status, a.body)
	}
	for _, ref := range []string{"nope", upper} {
		if a := c.status(ref); a.status != 400 || a.body != nil {
			t.Errorf("status of %s: %d %v", ref, a.status, a.body)
		}
	}
}

func TestAPIUserCreationRefusals(t *testing.T) {
	e := setup(t)
	sub, _ := e.svc.CreateSubscription(e.ctx, "collection", "")
	if a := e.call(http.MethodPost, "/v1_0/apiuser", map[string]string{"Ocp-Apim-Subscription-Key": sub},
		map[string]string{"providerCallbackHost": "acme.example"}); a.status != 500 || a.body != nil {
		t.Errorf("no X-Reference-Id: %d %v", a.status, a.body)
	}
	for _, body := range []string{`{}`, `{"providerCallbackHost":""}`, `{"providerCallbackHost":null}`} {
		h := map[string]string{"Ocp-Apim-Subscription-Key": sub, "X-Reference-Id": ref1}
		if a := e.call(http.MethodPost, "/v1_0/apiuser", h, []byte(body)); a.status != 400 || a.body != nil {
			t.Errorf("%s: %d %v", body, a.status, a.body)
		}
	}
}

func TestNumbersAreTakenForTextFields(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	d := e.user("disbursement", "sandbox")
	body := `{"amount":100,"currency":"EUR","externalId":7,"payer":{"partyIdType":"MSISDN","partyId":46733123453},` +
		`"payerMessage":7,"payeeNote":7}`
	if a := c.requestToPay(ref1, []byte(body), nil); a.status != 202 {
		t.Fatalf("pay: %d %v", a.status, a.body)
	}
	if a := c.status(ref1); a.body["amount"] != "100" || a.body["externalId"] != "7" || a.body["payerMessage"] != "7" {
		t.Errorf("status: %v", a.body)
	}
	h := d.headers(map[string]string{"X-Reference-Id": ref2})
	body = `{"amount":"10","currency":"EUR","externalId":"x","payee":{"partyIdType":"MSISDN","partyId":"46733123453"},` +
		`"payerMessage":7,"payeeNote":7}`
	if a := e.call(http.MethodPost, "/disbursement/v1_0/transfer", h, []byte(body)); a.status != 202 {
		t.Errorf("transfer: %d %v", a.status, a.body)
	}
	sub, _ := e.svc.CreateSubscription(e.ctx, "collection", "")
	h = map[string]string{"Ocp-Apim-Subscription-Key": sub, "X-Reference-Id": "7d9a5a6c-3e4f-4a01-9c2d-3e4f5a6b7c8d"}
	if a := e.call(http.MethodPost, "/v1_0/apiuser", h, []byte(`{"providerCallbackHost":7}`)); a.status != 201 {
		t.Errorf("api user: %d %v", a.status, a.body)
	}
	if a := c.requestToPay("8e0b6b7d-4f5a-4b12-8d3e-4f5a6b7c8d9e", []byte(`{"amount":"10","currency":"EUR","externalId":"x",`+
		`"payer":{"partyIdType":"MSISDN","partyId":"46733123453"},"payerMessage":true}`), nil); a.status != 500 {
		t.Errorf("a boolean is still refused: %d %v", a.status, a.body)
	}
}

func TestAnAmountWithAnExponentIsTaken(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	if a := c.requestToPay(ref1, pay("46733123453", "1e2", "EUR"), nil); a.status != 202 {
		t.Fatalf("pay: %d %v", a.status, a.body)
	}
	acct, _ := e.svc.Account(e.ctx, c.user)
	if acct.Balance != 100_00 {
		t.Errorf("1e2 EUR paid %d cents", acct.Balance)
	}
	d := e.user("disbursement", "sandbox")
	if a := d.post("refund", ref2, refund(ref1, "100")); a.status != 202 {
		t.Errorf("refund of a 1e2 payment: %d %v", a.status, a.body)
	}
}

func TestTheStatusEchoesTheAmountInItsShortestForm(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	refs := []string{ref1, ref2, ref3, "2b6f0c1e-8d4a-4f3b-9e7c-1a2b3c4d5e6f"}
	for i, tc := range []struct{ sent, echoed string }{{"1e2", "100"}, {"0100", "100"}, {"1.50", "1.5"}, {"1.5e1", "15"}} {
		if a := c.requestToPay(refs[i], pay("46733123453", tc.sent, "EUR"), nil); a.status != 202 {
			t.Fatalf("%s: %d %v", tc.sent, a.status, a.body)
		}
		if got := c.status(refs[i]).body["amount"]; got != tc.echoed {
			t.Errorf("%s echoed as %v, want %s", tc.sent, got, tc.echoed)
		}
	}
}

func TestAnAmountTooLargeToHoldIsNotCalledADecimalsError(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	a := c.requestToPay(ref1, pay("46733123453", "1e30", "EUR"), nil)
	if a.status != 400 || a.body["code"] != "VALIDATION_ERROR" || a.body["message"] != "amount is too large." {
		t.Errorf("%d %v", a.status, a.body)
	}
}

func TestACurrencyThatIsNotISO4217IsRefused(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	for i, cur := range []any{nil, "", "eur", "ABC", 978} {
		body := pay("46733123453", "10", "EUR")
		if cur == nil {
			delete(body, "currency")
		} else {
			body["currency"] = cur
		}
		ref := fmt.Sprintf("5b7f3e4a-1c2d-4e8f-9a0b-1c2d3e4f5a%02d", i)
		if a := c.requestToPay(ref, body, nil); a.status != 400 || a.body != nil {
			t.Errorf("currency %v: %d %v", cur, a.status, a.body)
		}
	}
	if a := c.requestToPay(ref1, pay("46733123453", "10", "XAF"), nil); a.status != 500 || a.body["code"] != "INVALID_CURRENCY" {
		t.Errorf("another real currency: %d %v", a.status, a.body)
	}
}

func TestANullBodyOrAMissingAmount(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	if a := c.requestToPay(ref1, []byte("null"), nil); a.status != 500 || a.body != nil {
		t.Errorf("null body: %d %v", a.status, a.body)
	}
	if a := c.requestToPay(ref1, []byte("{}"), nil); a.status != 400 || a.body != nil {
		t.Errorf("empty object: %d %v", a.status, a.body)
	}
	body := pay("46733123453", "10", "EUR")
	delete(body, "amount")
	if a := c.requestToPay(ref1, body, nil); a.status != 400 || a.body != nil {
		t.Errorf("no amount: %d %v", a.status, a.body)
	}
}

func TestAnExternalIDIsNeeded(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	for i, id := range []any{"missing", nil, "   "} {
		body := pay("46733123453", "10", "EUR")
		body["externalId"] = id
		if id == "missing" {
			delete(body, "externalId")
		}
		ref := fmt.Sprintf("5b7f3e4a-1c2d-4e8f-9a0b-1c2d3e4f5a%02d", i)
		if a := c.requestToPay(ref, body, nil); a.status != 400 || a.body != nil {
			t.Errorf("externalId %v: %d %v", id, a.status, a.body)
		}
	}
	body := pay("46733123453", "10", "EUR")
	body["externalId"] = ""
	if a := c.requestToPay(ref1, body, nil); a.status != 202 {
		t.Errorf("empty externalId: %d %v", a.status, a.body)
	}
}

func TestAPartyMTNCannotReadFailsThePayment(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	parties := []map[string]any{{}, {"partyId": "46733123453"}, {"partyIdType": "", "partyId": "46733123453"},
		{"partyIdType": "FOO", "partyId": "46733123453"}, {"partyIdType": "MSISDN"}}
	for i, p := range parties {
		body := pay("46733123453", "10", "EUR")
		body["payer"] = p
		ref := fmt.Sprintf("5b7f3e4a-1c2d-4e8f-9a0b-1c2d3e4f5a%02d", i)
		if a := c.requestToPay(ref, body, nil); a.status != 500 || a.body != nil {
			t.Errorf("payer %v: %d %v", p, a.status, a.body)
		}
	}
	body := pay("46733123453", "10", "EUR")
	body["payer"] = map[string]any{"partyIdType": "msisdn", "partyId": "46733123453"}
	if a := c.requestToPay(ref1, body, nil); a.status != 202 {
		t.Errorf("lower-case msisdn: %d %v", a.status, a.body)
	}
	delete(body, "payer")
	if a := c.requestToPay(ref2, body, nil); a.status != 400 {
		t.Errorf("no payer: %d %v", a.status, a.body)
	}
}

func TestAnEmptyCallbackOrAFormContentType(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	if a := c.requestToPay(ref1, pay("46733123453", "10", "EUR"), map[string]string{"X-Callback-Url": ""}); a.status != 500 || a.body != nil {
		t.Errorf("empty callback: %d %v", a.status, a.body)
	}
	if a := c.requestToPay(ref2, pay("46733123453", "10", "EUR"), map[string]string{"Content-Type": noHeader}); a.status != 202 {
		t.Errorf("no Content-Type: %d %v", a.status, a.body)
	}
	if a := c.requestToPay("2b6f0c1e-8d4a-4f3b-9e7c-1a2b3c4d5e6f", pay("46733123453", "10", "EUR"),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"}); a.status != 400 || a.body != nil {
		t.Errorf("form Content-Type: %d %v", a.status, a.body)
	}
	if a := c.requestToPay("7d9a5a6c-3e4f-4a01-9c2d-3e4f5a6b7c8d", pay("46733123453", "10", "EUR"),
		map[string]string{"Content-Type": "text/plain"}); a.status != 202 {
		t.Errorf("text Content-Type: %d %v", a.status, a.body)
	}
}

func TestARefundNeedsAReferenceToRefund(t *testing.T) {
	e := setup(t)
	d := e.user("disbursement", "sandbox")
	for i, of := range []any{"missing", "", "nope", 7} {
		body := refund(ref1, "1")
		body["referenceIdToRefund"] = of
		if of == "missing" {
			delete(body, "referenceIdToRefund")
		}
		ref := fmt.Sprintf("5b7f3e4a-1c2d-4e8f-9a0b-1c2d3e4f5a%02d", i)
		if a := d.post("refund", ref, body); a.status != 400 || a.body != nil {
			t.Errorf("referenceIdToRefund %v: %d %v", of, a.status, a.body)
		}
	}
}

func TestAPathMTNDoesNotHave(t *testing.T) {
	e := setup(t)
	d := e.user("disbursement", "sandbox")
	for _, p := range []string{"/collection/v1_0/transfer/" + ref1, "/disbursement/v1_0/nope", "/v1_0/apiuser/" + ref1 + "/nope"} {
		a := e.call(http.MethodGet, p, d.headers(nil), nil)
		if a.status != 404 || a.ctype != "application/json" || a.body["message"] != "Resource not found" || a.body["statusCode"] != float64(404) {
			t.Errorf("%s: %d %s %v", p, a.status, a.ctype, a.body)
		}
	}
}

func TestAccountHolderPaths(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	cases := []struct {
		kind, id string
		status   int
		ctype    string
	}{
		{"msisdn", "abc", 400, ""},
		{"msisdn", "+46733123453", 404, ""},
		{"email", "46733123453", 400, ""},
		{"email", "+46733123453", 404, ""},
		{"party_code", "abc", 400, ""},
		{"party_code", "+46733123453", 404, ""},
		{"MSISDN", "46733123453", 200, "text/html; charset=utf-8"},
		{"foo", "abc", 200, "text/html; charset=utf-8"},
	}
	for _, tc := range cases {
		a := e.call(http.MethodGet, "/collection/v1_0/accountholder/"+tc.kind+"/"+tc.id+"/active", c.headers(nil), nil)
		if a.status != tc.status || a.ctype != tc.ctype || a.body != nil {
			t.Errorf("%s/%s: %d %q %v", tc.kind, tc.id, a.status, a.ctype, a.body)
		}
	}
	a := e.call(http.MethodGet, "/collection/v1_0/accountholder/msisdn/46733123453/active", c.headers(nil), nil)
	if a.status != 500 || a.body["code"] != "NOT_ALLOWED_TARGET_ENVIRONMENT" {
		t.Errorf("sandbox number: %d %v", a.status, a.body)
	}
}

func TestATokenCallWithCredentialsThatAreNotBase64(t *testing.T) {
	e := setup(t)
	m := e.merchant("sandbox")
	for _, auth := range []string{"Basic ***", "basic ***", "BASIC ***"} {
		if a := m.tokenWith(&auth); a.status != 200 || a.ctype != "text/html; charset=utf-8" || a.body != nil {
			t.Errorf("%s: %d %q %v", auth, a.status, a.ctype, a.body)
		}
	}
}

func TestAnAmountWithMoreThanAHundredDecimalsIsNotRounded(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	a := c.requestToPay(ref1, pay("46733123453", "1."+strings.Repeat("0", 100)+"1", "EUR"), nil)
	if a.status != 400 || a.body["message"] != "amount has more decimals than the currency." {
		t.Errorf("%d %v", a.status, a.body)
	}
}

func TestAnAmountWithAThreeDigitExponentIsANumber(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	for i, tc := range []struct {
		amount string
		status int
	}{{"1e100", 400}, {"1E+100", 400}, {"1e999", 500}} {
		a := c.requestToPay([]string{ref1, ref2, ref3}[i], pay("46733123453", tc.amount, "EUR"), nil)
		if a.status != tc.status || (tc.status == 400 && a.body["message"] != "amount is too large.") {
			t.Errorf("%s: %d %v", tc.amount, a.status, a.body)
		}
	}
}

func TestATokenCallReadsBase64WithoutPadding(t *testing.T) {
	e := setup(t)
	m := e.merchant("sandbox")
	odd := "Basic dXNlcjpwYXM"
	if a := m.tokenWith(&odd); a.status != 500 || a.body["error"] != "login_failed" {
		t.Errorf("user:pas: %d %q %v", a.status, a.ctype, a.body)
	}
	good := "Basic " + base64.RawStdEncoding.EncodeToString([]byte(m.user+":"+m.key))
	if a := m.tokenWith(&good); a.status != 200 || a.body["access_token"] == nil {
		t.Errorf("own login: %d %q %v", a.status, a.ctype, a.body)
	}
}

func TestATokenCallWithAKeyNotShapedLikeOneFailsTheLogin(t *testing.T) {
	e := setup(t)
	m := e.merchant("sandbox")
	for _, key := range []string{"0", strings.Repeat("0", 31), strings.Repeat("0", 33), strings.ToUpper(m.key), m.key + "0", strings.Repeat("a", 31) + "-"} {
		odd := *m
		odd.key = key
		if a := odd.token(); a.status != 500 || a.body["error"] != "login_failed" {
			t.Errorf("key %q: %d %v", key, a.status, a.body)
		}
	}
	for _, key := range []string{strings.Repeat("0", 32), strings.Repeat("z", 32)} {
		odd := *m
		odd.key = key
		if a := odd.token(); a.status != 401 || a.body["error"] != "invalid_client" {
			t.Errorf("key %q: %d %v", key, a.status, a.body)
		}
	}
}

func TestAnAmountADoubleCannotHoldIsCheckedAfterItsSign(t *testing.T) {
	e := setup(t)
	c := e.merchant("sandbox")
	for i, tc := range []struct {
		amount string
		status int
	}{{"-1e999", 400}, {"1e-999", 500}, {"0e999", 400}} {
		if a := c.requestToPay([]string{ref1, ref2, ref3}[i], pay("46733123453", tc.amount, "EUR"), nil); a.status != tc.status || a.body != nil {
			t.Errorf("%s: %d %v", tc.amount, a.status, a.body)
		}
	}
}
