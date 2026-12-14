package pawapay_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/clock"
	"github.com/chrismoussounda/mbongo/internal/faults"
	"github.com/chrismoussounda/mbongo/internal/pawapay"
	"github.com/chrismoussounda/mbongo/internal/report"
)

var start = time.Date(2026, 12, 8, 9, 36, 39, 0, time.UTC)

const callbackURL = "https://acme.example/pawapay/callback"

type callback struct {
	url    string
	header http.Header
	raw    []byte
	body   map[string]any
}

type env struct {
	t         *testing.T
	ctx       context.Context
	clock     *clock.Manual
	books     *bank.Bank
	svc       *pawapay.Service
	rules     *faults.Injector
	server    *httptest.Server
	account   pawapay.Account
	mu        sync.Mutex
	callbacks []callback
	answers   []int
}

func setup(t *testing.T, a pawapay.Account) *env {
	t.Helper()
	e := &env{t: t, ctx: context.Background(), clock: clock.NewManual(start)}
	var err error
	e.books, err = bank.Open(e.ctx, filepath.Join(t.TempDir(), "p.db"), e.clock)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	e.svc, err = pawapay.New(e.ctx, e.books, logger,
		func(_ context.Context, u string, header http.Header, body []byte) (int, error) {
			var m map[string]any
			_ = json.Unmarshal(body, &m)
			e.mu.Lock()
			defer e.mu.Unlock()
			e.callbacks = append(e.callbacks, callback{u, header, body, m})
			if len(e.answers) == 0 {
				return http.StatusOK, nil
			}
			code := e.answers[0]
			e.answers = e.answers[1:]
			return code, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if e.rules, err = faults.New(e.ctx, e.books.DB()); err != nil {
		t.Fatal(err)
	}
	journal, err := report.New(e.ctx, e.books.DB(), e.clock, logger)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.WithFaults(e.rules).WithReport(journal)
	if e.account, err = e.svc.CreateAccount(e.ctx, a); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	e.svc.Routes(mux)
	e.server = httptest.NewServer(mux)
	t.Cleanup(func() { e.server.Close(); e.svc.Wait(); _ = e.books.Close() })
	return e
}

func acme() pawapay.Account {
	return pawapay.Account{Name: "Acme Shop", CallbackURL: callbackURL, SignedCallbacks: true}
}

// call sends body as JSON, or as is when it is a string; token "" sends no Authorization.
func (e *env) call(method, path, token string, body any) (int, any) {
	e.t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		r = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		r = bytes.NewReader(raw)
	}
	req, _ := http.NewRequestWithContext(e.ctx, method, e.server.URL+path, r)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var out any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	return res.StatusCode, out
}

func (e *env) deposit(id, phone, provider, amount string) map[string]any {
	e.t.Helper()
	status, out := e.call("POST", "/v2/deposits", e.account.Token, map[string]any{"depositId": id, "amount": amount,
		"currency": "XAF", "payer": map[string]any{"type": "MMO",
			"accountDetails": map[string]any{"phoneNumber": phone, "provider": provider}}})
	if status != http.StatusOK {
		e.t.Fatalf("deposit: %d %v", status, out)
	}
	return out.(map[string]any)
}

// state is the deposit's status and failure code, as the status call gives them.
func (e *env) state(id string) (string, string) {
	e.t.Helper()
	_, out := e.call("GET", "/v2/deposits/"+id, e.account.Token, nil)
	data, _ := out.(map[string]any)["data"].(map[string]any)
	reason, _ := data["failureReason"].(map[string]any)
	code, _ := reason["failureCode"].(string)
	status, _ := data["status"].(string)
	return status, code
}

func (e *env) sent() []callback {
	e.svc.Wait()
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]callback(nil), e.callbacks...)
}

type recorded struct {
	Name    string          `json:"name"`
	Method  string          `json:"method"`
	Path    string          `json:"path"`
	Request json.RawMessage `json:"request"`
	Status  int             `json:"status"`
	Body    any             `json:"body"`
}

// TestSandboxReplay sends the requests made to pawaPay's sandbox on 8 and 9 Dec 2026, in their order, and
// expects the same answers, times and Mbongo's own ids aside.
func TestSandboxReplay(t *testing.T) {
	raw, err := os.ReadFile("testdata/sandbox-answers.json")
	if err != nil {
		t.Fatal(err)
	}
	var list []recorded
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	e := setup(t, acme())
	for _, r := range list {
		token := e.account.Token
		switch {
		case r.Name == "no token":
			token = ""
		case strings.HasPrefix(r.Name, "bad token"):
			token = "wrong"
		}
		var body any
		if len(r.Request) > 0 {
			var s string
			if json.Unmarshal(r.Request, &s) == nil {
				body = s
			} else {
				body = r.Request
			}
		}
		status, got := e.call(r.Method, r.Path, token, body)
		want := normalize(r.Body)
		got = normalize(got)
		if status != r.Status || !reflect.DeepEqual(got, want) {
			g, _ := json.Marshal(got)
			w, _ := json.Marshal(want)
			t.Errorf("%s: got %d %s\nwant %d %s", r.Name, status, g, r.Status, w)
		}
	}
}

var pemKey = regexp.MustCompile(`^-----BEGIN PUBLIC KEY-----\n[A-Za-z0-9+/=\n]+-----END PUBLIC KEY-----\n$`)

// normalize blanks what differs between runs: times, the operator's transaction id, the key, and the
// name shown to the payer, which the sandbox gives one provider only.
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			switch {
			case k == "created" || k == "providerTransactionId":
				out[k] = "<set>"
			case k == "key" && pemKey.MatchString(fmt.Sprint(val)):
				out[k] = "<pem>"
			case k == "nameDisplayedToCustomer":
			default:
				out[k] = normalize(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = normalize(x[i])
		}
		return out
	}
	return v
}

func TestSignedCallbackVerifies(t *testing.T) {
	e := setup(t, acme())
	e.deposit("3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a01", "242063456789", "MTN_MOMO_COG", "100")
	cbs := e.sent()
	if len(cbs) != 1 {
		t.Fatalf("%d callbacks", len(cbs))
	}
	cb := cbs[0]
	if cb.url != callbackURL || cb.body["status"] != "COMPLETED" {
		t.Fatalf("callback %s %v", cb.url, cb.body)
	}
	_, keys := e.call("GET", "/v2/public-key/http", e.account.Token, nil)
	block, _ := pem.Decode([]byte(keys.([]any)[0].(map[string]any)["key"].(string)))
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if !verify(t, pub.(*ecdsa.PublicKey), cb) {
		t.Fatalf("signature does not verify: %v", cb.header)
	}
	// One byte changed in the body breaks the digest.
	cb.raw = append(bytes.Clone(cb.raw[:len(cb.raw)-1]), ' ')
	if verify(t, pub.(*ecdsa.PublicKey), cb) {
		t.Fatal("a changed body still verifies")
	}
}

// verify checks a callback the way a merchant does, after RFC 9421.
func verify(t *testing.T, pub *ecdsa.PublicKey, cb callback) bool {
	t.Helper()
	sum := sha512.Sum512(cb.raw)
	if cb.header.Get("Content-Digest") != "sha-512=:"+base64.StdEncoding.EncodeToString(sum[:])+":" {
		return false
	}
	params, ok := strings.CutPrefix(cb.header.Get("Signature-Input"), "sig-pp=")
	if !ok || !strings.Contains(params, `keyid="HTTP_EC_P256_KEY:1"`) || !strings.Contains(params, "expires=") {
		t.Fatalf("Signature-Input %q", cb.header.Get("Signature-Input"))
	}
	u, _ := url.Parse(cb.url)
	base := strings.Join([]string{
		`"@method": POST`, `"@authority": ` + u.Host, `"@path": ` + u.Path,
		`"signature-date": ` + cb.header.Get("Signature-Date"), `"content-digest": ` + cb.header.Get("Content-Digest"),
		`"content-type": ` + cb.header.Get("Content-Type"), `"@signature-params": ` + params}, "\n")
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(strings.TrimPrefix(cb.header.Get("Signature"), "sig-pp=:"), ":"))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(base))
	return ecdsa.VerifyASN1(pub, digest[:], sig)
}

func TestUnsignedCallbackHasNoSignature(t *testing.T) {
	a := acme()
	a.SignedCallbacks = false
	e := setup(t, a)
	e.deposit("3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a02", "242063456039", "MTN_MOMO_COG", "100")
	cbs := e.sent()
	if len(cbs) != 1 || cbs[0].header.Get("Signature") != "" || cbs[0].body["status"] != "FAILED" {
		t.Fatalf("callbacks %+v", cbs)
	}
}

func TestPayerApprovesOnPhone(t *testing.T) {
	e := setup(t, acme())
	if _, err := e.books.OpenCustomer(e.ctx, bank.MTN, "242061234567", "XAF", 5000); err != nil {
		t.Fatal(err)
	}
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a03"
	if out := e.deposit(id, "242061234567", "MTN_MOMO_COG", "1000"); out["status"] != "ACCEPTED" {
		t.Fatalf("deposit %v", out)
	}
	if st, _ := e.state(id); st != "PROCESSING" {
		t.Fatalf("status %s", st)
	}
	phone := e.svc.Phone(bank.MTN)
	prompts, err := phone.Prompts(e.ctx, "242061234567")
	if err != nil || len(prompts) != 1 || prompts[0].Payee != "PAWAPAY" || prompts[0].Message != "Acme Shop" {
		t.Fatalf("prompts %+v %v", prompts, err)
	}
	if err := phone.Answer(e.ctx, prompts[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.state(id); st != "COMPLETED" {
		t.Fatalf("status %s", st)
	}
	if cbs := e.sent(); len(cbs) != 1 || cbs[0].body["status"] != "COMPLETED" {
		t.Fatalf("callbacks %+v", cbs)
	}
	balances, err := e.svc.Balances(e.ctx, e.account.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range balances {
		if want := map[bank.Operator]int64{bank.MTN: 960, bank.Airtel: 0}[b.Operator]; b.Balance != want {
			t.Errorf("%s wallet %d, want %d", b.Operator, b.Balance, want)
		}
	}
	if err := phone.Answer(e.ctx, prompts[0].ID, false); err == nil {
		t.Fatal("answered twice")
	}
}

func TestAirtelWalletHasNo242(t *testing.T) {
	e := setup(t, acme())
	if _, err := e.books.OpenCustomer(e.ctx, bank.Airtel, "051234567", "XAF", 500); err != nil {
		t.Fatal(err)
	}
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a04"
	e.deposit(id, "242051234567", "AIRTEL_COG", "1000")
	if err := e.svc.Refuse(e.ctx, e.account.ID, id); err != nil {
		t.Fatal(err)
	}
	if st, code := e.state(id); st != "FAILED" || code != "PAYMENT_NOT_APPROVED" {
		t.Fatalf("status %s %s", st, code)
	}
	id = "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a05"
	e.deposit(id, "242051234567", "AIRTEL_COG", "1000")
	if err := e.svc.Approve(e.ctx, e.account.ID, id); err != nil {
		t.Fatal(err)
	}
	if st, code := e.state(id); st != "FAILED" || code != "INSUFFICIENT_BALANCE" {
		t.Fatalf("status %s %s", st, code)
	}
}

func TestUnknownPayerFails(t *testing.T) {
	e := setup(t, acme())
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a06"
	if out := e.deposit(id, "242069999999", "MTN_MOMO_COG", "100"); out["status"] != "ACCEPTED" {
		t.Fatalf("deposit %v", out)
	}
	if st, code := e.state(id); st != "FAILED" || code != "PAYER_NOT_FOUND" {
		t.Fatalf("status %s %s", st, code)
	}
	if cbs := e.sent(); len(cbs) != 1 {
		t.Fatalf("%d callbacks", len(cbs))
	}
}

func TestUnansweredDepositExpires(t *testing.T) {
	e := setup(t, acme())
	if _, err := e.books.OpenCustomer(e.ctx, bank.MTN, "242061234567", "XAF", 5000); err != nil {
		t.Fatal(err)
	}
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a07"
	e.deposit(id, "242061234567", "MTN_MOMO_COG", "1000")
	e.clock.Advance(6 * time.Minute)
	if _, err := e.books.ExpireDue(e.ctx); err != nil {
		t.Fatal(err)
	}
	if st, code := e.state(id); st != "FAILED" || code != "PAYMENT_NOT_APPROVED" {
		t.Fatalf("status %s %s", st, code)
	}
	if cbs := e.sent(); len(cbs) != 1 || cbs[0].body["status"] != "FAILED" {
		t.Fatalf("callbacks %+v", cbs)
	}
}

func TestAmbiguousHoldsReconciliation(t *testing.T) {
	a := acme()
	a.AutoApprove = true
	e := setup(t, a)
	if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: "deposit", Fault: faults.Ambiguous,
		Delay: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.books.OpenCustomer(e.ctx, bank.MTN, "242061234567", "XAF", 5000); err != nil {
		t.Fatal(err)
	}
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a08"
	e.deposit(id, "242061234567", "MTN_MOMO_COG", "1000")
	if st, _ := e.state(id); st != "IN_RECONCILIATION" {
		t.Fatalf("status %s", st)
	}
	if cbs := e.sent(); len(cbs) != 0 {
		t.Fatalf("callback before the end of reconciliation: %+v", cbs)
	}
	e.clock.Advance(61 * time.Second)
	if st, _ := e.state(id); st != "COMPLETED" {
		t.Fatalf("status %s", st)
	}
	if cbs := e.sent(); len(cbs) != 1 {
		t.Fatalf("%d callbacks", len(cbs))
	}
}

func TestCallbackRules(t *testing.T) {
	e := setup(t, acme())
	if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: faults.Callback,
		Fault: faults.CallbackTwice, Phone: "242063456789", Times: 1}); err != nil {
		t.Fatal(err)
	}
	e.deposit("3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a09", "242063456789", "MTN_MOMO_COG", "100")
	if cbs := e.sent(); len(cbs) != 2 {
		t.Fatalf("%d callbacks, want 2", len(cbs))
	}
	if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: faults.Callback,
		Fault: faults.CallbackNever}); err != nil {
		t.Fatal(err)
	}
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a10"
	e.deposit(id, "242063456789", "MTN_MOMO_COG", "100")
	if cbs := e.sent(); len(cbs) != 2 {
		t.Fatalf("%d callbacks, want still 2", len(cbs))
	}
	// Resend sends the callback the rule held back.
	if _, out := e.call("POST", "/v2/deposits/resend-callback/"+id, e.account.Token, nil); out.(map[string]any)["status"] != "ACCEPTED" {
		t.Fatalf("resend %v", out)
	}
	if cbs := e.sent(); len(cbs) != 3 {
		t.Fatalf("%d callbacks, want 3", len(cbs))
	}
}

func (e *env) failing(n, code int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for range n {
		e.answers = append(e.answers, code)
	}
}

func (e *env) later(d time.Duration) []callback {
	e.svc.Wait()
	e.clock.Advance(d)
	return e.sent()
}

func TestAFailedCallbackIsRetriedOnPawapaysSchedule(t *testing.T) {
	e := setup(t, acme())
	e.failing(3, http.StatusInternalServerError)
	e.deposit("3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a21", "242063456789", "MTN_MOMO_COG", "100")
	if cbs := e.sent(); len(cbs) != 1 {
		t.Fatalf("%d callbacks, want 1", len(cbs))
	}
	if cbs := e.later(59 * time.Second); len(cbs) != 1 {
		t.Fatalf("%d callbacks before a minute, want 1", len(cbs))
	}
	for i, wait := range []time.Duration{time.Second, time.Minute, 3 * time.Minute} {
		if cbs := e.later(wait); len(cbs) != i+2 {
			t.Fatalf("attempt %d: %d callbacks", i+2, len(cbs))
		}
	}
	cbs := e.later(time.Hour)
	if len(cbs) != 4 {
		t.Fatalf("%d callbacks after a 200, want 4", len(cbs))
	}
	if !bytes.Equal(cbs[0].raw, cbs[3].raw) {
		t.Fatalf("retried body differs: %s / %s", cbs[0].raw, cbs[3].raw)
	}
	if cbs[0].header.Get("Signature-Date") == cbs[3].header.Get("Signature-Date") {
		t.Fatal("a retried callback keeps its first signature")
	}
	_, keys := e.call("GET", "/v2/public-key/http", e.account.Token, nil)
	block, _ := pem.Decode([]byte(keys.([]any)[0].(map[string]any)["key"].(string)))
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if !verify(t, pub.(*ecdsa.PublicKey), cbs[3]) {
		t.Fatalf("retried callback does not verify: %v", cbs[3].header)
	}
}

func TestACallbackStopsAfterEightAttempts(t *testing.T) {
	e := setup(t, acme())
	e.failing(20, http.StatusServiceUnavailable)
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a22"
	e.deposit(id, "242063456789", "MTN_MOMO_COG", "100")
	for _, wait := range []time.Duration{time.Minute, time.Minute, 3 * time.Minute, 5 * time.Minute,
		5 * time.Minute, 5 * time.Minute, 5 * time.Minute, time.Hour} {
		e.later(wait)
	}
	if cbs := e.sent(); len(cbs) != 8 {
		t.Fatalf("%d callbacks, want 8", len(cbs))
	}
	var n int
	if err := e.books.DB().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM report_callbacks
		WHERE reference = ? AND http_status = 503`, id).Scan(&n); err != nil || n != 8 {
		t.Fatalf("%d failed attempts recorded, %v", n, err)
	}
}

func TestA204IsRetried(t *testing.T) {
	e := setup(t, acme())
	e.failing(1, http.StatusNoContent)
	e.deposit("3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a23", "242063456789", "MTN_MOMO_COG", "100")
	if cbs := e.later(time.Hour); len(cbs) != 2 {
		t.Fatalf("%d callbacks, want 2", len(cbs))
	}
}

func TestADuplicateCallbackIsNotRetried(t *testing.T) {
	e := setup(t, acme())
	if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: faults.Callback,
		Fault: faults.CallbackTwice, Times: 1}); err != nil {
		t.Fatal(err)
	}
	e.failing(2, http.StatusInternalServerError)
	e.deposit("3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a24", "242063456789", "MTN_MOMO_COG", "100")
	if cbs := e.later(time.Hour); len(cbs) != 3 {
		t.Fatalf("%d callbacks, want 3", len(cbs))
	}
}

func TestAResendReplacesTheRetries(t *testing.T) {
	e := setup(t, acme())
	e.failing(1, http.StatusInternalServerError)
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a25"
	e.deposit(id, "242063456789", "MTN_MOMO_COG", "100")
	e.sent()
	if _, out := e.call("POST", "/v2/deposits/resend-callback/"+id, e.account.Token, nil); out.(map[string]any)["status"] != "ACCEPTED" {
		t.Fatalf("resend %v", out)
	}
	if cbs := e.later(time.Hour); len(cbs) != 2 {
		t.Fatalf("%d callbacks, want 2", len(cbs))
	}
}

func TestARetryReadsTheAccountAgain(t *testing.T) {
	e := setup(t, acme())
	e.failing(1, http.StatusInternalServerError)
	e.deposit("3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a26", "242063456789", "MTN_MOMO_COG", "100")
	e.sent()
	if err := e.svc.SetSignedCallbacks(e.ctx, e.account.ID, false); err != nil {
		t.Fatal(err)
	}
	cbs := e.later(time.Hour)
	if len(cbs) != 2 || cbs[0].header.Get("Signature") == "" || cbs[1].header.Get("Signature") != "" {
		t.Fatalf("%d callbacks, signatures %q then %q", len(cbs), cbs[0].header.Get("Signature"), cbs[len(cbs)-1].header.Get("Signature"))
	}
}

func TestCloseDropsPlannedRetries(t *testing.T) {
	e := setup(t, acme())
	e.failing(1, http.StatusInternalServerError)
	e.deposit("3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a27", "242063456789", "MTN_MOMO_COG", "100")
	e.sent()
	e.svc.Close()
	e.clock.Advance(time.Hour)
	if cbs := e.sent(); len(cbs) != 1 {
		t.Fatalf("%d callbacks, want 1", len(cbs))
	}
}

func TestRequestFaultsMatchThePayer(t *testing.T) {
	e := setup(t, acme())
	if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: "deposit",
		Fault: faults.RateLimited, Phone: "242063456789"}); err != nil {
		t.Fatal(err)
	}
	status, out := e.call("POST", "/v2/deposits", e.account.Token, map[string]any{
		"depositId": "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a11", "amount": "100", "currency": "XAF",
		"payer": map[string]any{"type": "MMO", "accountDetails": map[string]any{"phoneNumber": "242063456789",
			"provider": "MTN_MOMO_COG"}}})
	reason, _ := out.(map[string]any)["failureReason"].(map[string]any)
	if status != http.StatusTooManyRequests || reason["failureCode"] != "UNKNOWN_ERROR" {
		t.Fatalf("got %d %v", status, out)
	}
}

func TestRevokedToken(t *testing.T) {
	e := setup(t, acme())
	if err := e.svc.SetOff(e.ctx, e.account.ID, true); err != nil {
		t.Fatal(err)
	}
	status, out := e.call("GET", "/v2/active-conf", e.account.Token, nil)
	reason, _ := out.(map[string]any)["failureReason"].(map[string]any)
	if status != http.StatusUnauthorized || reason["failureCode"] != "AUTHENTICATION_ERROR" {
		t.Fatalf("got %d %v", status, out)
	}
}

func TestAnotherAccountsDepositIsNotFound(t *testing.T) {
	e := setup(t, acme())
	other, err := e.svc.CreateAccount(e.ctx, pawapay.Account{Name: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a12"
	e.deposit(id, "242063456789", "MTN_MOMO_COG", "100")
	if _, out := e.call("GET", "/v2/deposits/"+id, other.Token, nil); out.(map[string]any)["status"] != "NOT_FOUND" {
		t.Fatalf("other account sees %v", out)
	}
	// Each account has its own depositIds: the other one can use the same id.
	_, out := e.call("POST", "/v2/deposits", other.Token, map[string]any{"depositId": id, "amount": "100",
		"currency": "XAF", "payer": map[string]any{"type": "MMO",
			"accountDetails": map[string]any{"phoneNumber": "242063456789", "provider": "MTN_MOMO_COG"}}})
	if out.(map[string]any)["status"] != "ACCEPTED" {
		t.Fatalf("other account's deposit %v", out)
	}
	if _, out := e.call("GET", "/v2/deposits/"+id, other.Token, nil); out.(map[string]any)["status"] != "FOUND" {
		t.Fatalf("other account's status %v", out)
	}
}

func TestLedgerOutcome(t *testing.T) {
	e := setup(t, acme())
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a13"
	e.deposit(id, "242063456789", "MTN_MOMO_COG", "100")
	if got, err := e.svc.Outcome(e.ctx, e.account.ID, id, "deposit"); err != nil || got != report.Successful {
		t.Fatalf("outcome %q %v", got, err)
	}
	if got, err := e.svc.Outcome(e.ctx, e.account.ID, "nope", "deposit"); err != nil || got != "" {
		t.Fatalf("outcome %q %v", got, err)
	}
	if name, err := e.svc.ClientName(e.ctx, e.account.ID); err != nil || name != "Acme Shop" {
		t.Fatalf("name %q %v", name, err)
	}
}

func TestReconcilingTestNumberCannotBeAnswered(t *testing.T) {
	e := setup(t, acme())
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a20"
	e.deposit(id, "242063456129", "MTN_MOMO_COG", "100")
	phone := e.svc.Phone(bank.MTN)
	if prompts, err := phone.Waiting(e.ctx); err != nil || len(prompts) != 0 {
		t.Fatalf("prompts %+v %v", prompts, err)
	}
	if err := e.svc.Approve(e.ctx, e.account.ID, id); !errors.Is(err, pawapay.ErrDecided) {
		t.Fatalf("approve: %v", err)
	}
	if st, _ := e.state(id); st != "IN_RECONCILIATION" {
		t.Fatalf("status %s", st)
	}
}

func TestTestNumberIsToppedUp(t *testing.T) {
	e := setup(t, acme())
	if _, err := e.books.OpenCustomer(e.ctx, bank.MTN, "242063456789", "XAF", 50); err != nil {
		t.Fatal(err)
	}
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a21"
	e.deposit(id, "242063456789", "MTN_MOMO_COG", "100")
	if st, code := e.state(id); st != "COMPLETED" {
		t.Fatalf("status %s %s", st, code)
	}
}

func TestCustomerMessageCountsCharacters(t *testing.T) {
	e := setup(t, acme())
	msg := "Café Crème Délicieux 1" // 22 characters, 25 bytes
	_, out := e.call("POST", "/v2/deposits", e.account.Token, map[string]any{
		"depositId": "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a22", "amount": "100", "currency": "XAF",
		"customerMessage": msg, "payer": map[string]any{"type": "MMO",
			"accountDetails": map[string]any{"phoneNumber": "242063456789", "provider": "MTN_MOMO_COG"}}})
	if out.(map[string]any)["status"] != "ACCEPTED" {
		t.Fatalf("deposit %v", out)
	}
}

func TestMetadataOrderIsStable(t *testing.T) {
	e := setup(t, acme())
	for i := range 10 {
		id := fmt.Sprintf("3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b%02d", i)
		e.call("POST", "/v2/deposits", e.account.Token, map[string]any{"depositId": id, "amount": "100",
			"currency": "XAF", "metadata": []map[string]any{{"z": "1", "a": "2", "m": "3"}, {"b": "4"}},
			"payer": map[string]any{"type": "MMO",
				"accountDetails": map[string]any{"phoneNumber": "242063456789", "provider": "MTN_MOMO_COG"}}})
		req, _ := http.NewRequestWithContext(e.ctx, "GET", e.server.URL+"/v2/deposits/"+id, nil)
		req.Header.Set("Authorization", "Bearer "+e.account.Token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if !bytes.Contains(raw, []byte(`"metadata":{"a":"2","m":"3","z":"1","b":"4"}`)) {
			t.Fatalf("metadata order: %s", raw)
		}
	}
}

func TestReconciliationNeverGoesBackToProcessing(t *testing.T) {
	e := setup(t, acme())
	if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: "deposit", Fault: faults.Ambiguous,
		Delay: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.books.OpenCustomer(e.ctx, bank.MTN, "242061234567", "XAF", 5000); err != nil {
		t.Fatal(err)
	}
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a23"
	e.deposit(id, "242061234567", "MTN_MOMO_COG", "1000")
	e.clock.Advance(61 * time.Second)
	if st, _ := e.state(id); st != "IN_RECONCILIATION" {
		t.Fatalf("status %s after the hold, payer not answered yet", st)
	}
	if err := e.svc.Approve(e.ctx, e.account.ID, id); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.state(id); st != "COMPLETED" {
		t.Fatalf("status %s", st)
	}
}

func TestOptionalFieldOfTheWrongTypeIsInvalid(t *testing.T) {
	e := setup(t, acme())
	for field, value := range map[string]any{"metadata": map[string]any{"orderId": "1"}, "customerMessage": 42,
		"clientReferenceId": true, "preAuthorisationCode": 7} {
		status, out := e.call("POST", "/v2/deposits", e.account.Token, map[string]any{
			"depositId": "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a24", "amount": "100", "currency": "XAF", field: value,
			"payer": map[string]any{"type": "MMO",
				"accountDetails": map[string]any{"phoneNumber": "242063456789", "provider": "MTN_MOMO_COG"}}})
		reason, _ := out.(map[string]any)["failureReason"].(map[string]any)
		if status != http.StatusBadRequest || reason["failureCode"] != "INVALID_PARAMETER" ||
			!strings.Contains(fmt.Sprint(reason["failureMessage"]), "'"+field+"'") {
			t.Errorf("%s: %d %v", field, status, out)
		}
	}
}

func TestTokenRevokedFaultAnswersAsARevokedToken(t *testing.T) {
	e := setup(t, acme())
	if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: "deposit", Fault: faults.TokenRevoked}); err != nil {
		t.Fatal(err)
	}
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a25"
	status, out := e.call("POST", "/v2/deposits", e.account.Token, map[string]any{"depositId": id, "amount": "100",
		"currency": "XAF", "payer": map[string]any{"type": "MMO",
			"accountDetails": map[string]any{"phoneNumber": "242063456789", "provider": "MTN_MOMO_COG"}}})
	m := out.(map[string]any)
	if status != http.StatusUnauthorized || m["depositId"] != id || m["status"] != "REJECTED" {
		t.Fatalf("got %d %v", status, out)
	}
}

func TestStuckRuleBeatsTestNumber(t *testing.T) {
	e := setup(t, acme())
	if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: "deposit", Fault: faults.Stuck}); err != nil {
		t.Fatal(err)
	}
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a26"
	e.deposit(id, "242063456789", "MTN_MOMO_COG", "100")
	if st, _ := e.state(id); st != "PROCESSING" {
		t.Fatalf("status %s", st)
	}
	if cbs := e.sent(); len(cbs) != 0 {
		t.Fatalf("callbacks %+v", cbs)
	}
}

func TestResendWithoutCallbackURLShowsInTheReport(t *testing.T) {
	a := acme()
	a.CallbackURL = ""
	e := setup(t, a)
	id := "3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0a27"
	e.deposit(id, "242063456789", "MTN_MOMO_COG", "100")
	if _, out := e.call("POST", "/v2/deposits/resend-callback/"+id, e.account.Token, nil); out.(map[string]any)["status"] != "ACCEPTED" {
		t.Fatalf("resend %v", out)
	}
	e.svc.Wait()
	var n int
	if err := e.books.DB().QueryRowContext(e.ctx, `SELECT COUNT(*) FROM report_callbacks
		WHERE reference = ? AND error = 'the account has no callback URL'`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d failed callbacks recorded, %v", n, err)
	}
}

func TestTokenUseIsKeptToTheHour(t *testing.T) {
	e := setup(t, acme())
	used := func() time.Time {
		a, err := e.svc.Account(e.ctx, e.account.ID)
		if err != nil {
			t.Fatal(err)
		}
		return a.LastUsed
	}
	if !used().Equal(start) {
		t.Fatalf("new account %v", used())
	}
	e.clock.Advance(30 * time.Minute)
	e.call("GET", "/v2/active-conf", e.account.Token, nil)
	if !used().Equal(start) {
		t.Errorf("within the hour %v", used())
	}
	e.clock.Advance(31 * time.Minute)
	e.call("GET", "/v2/active-conf", e.account.Token, nil)
	if !used().Equal(start.Add(61 * time.Minute)) {
		t.Errorf("after the hour %v", used())
	}
}

func TestAccountsFromBeforeLastUseStartFromMbongosClock(t *testing.T) {
	e := setup(t, acme())
	if _, err := e.books.DB().ExecContext(e.ctx, "UPDATE pawapay_accounts SET last_used_at = 0"); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(40 * 24 * time.Hour)
	svc, err := pawapay.New(e.ctx, e.books, slog.New(slog.NewTextHandler(io.Discard, nil)),
		func(context.Context, string, http.Header, []byte) (int, error) { return http.StatusOK, nil })
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.Account(e.ctx, e.account.ID)
	if err != nil || !a.LastUsed.Equal(e.clock.Now()) {
		t.Fatalf("last used %v, want %v (%v)", a.LastUsed, e.clock.Now(), err)
	}
}
