package pawapay_test

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/faults"
	"github.com/chrismoussounda/mbongo/internal/report"
)

func payoutBody(id, phone, provider, amount string) map[string]any {
	return map[string]any{"payoutId": id, "amount": amount, "currency": "XAF",
		"recipient": map[string]any{"type": "MMO", "accountDetails": map[string]any{"phoneNumber": phone, "provider": provider}}}
}

func (e *env) fund(provider string, amount int64) {
	e.t.Helper()
	if _, err := e.svc.Fund(e.ctx, e.account.ID, provider, amount); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) send(path string, body any) (int, map[string]any) {
	e.t.Helper()
	status, out := e.call("POST", path, e.account.Token, body)
	m, _ := out.(map[string]any)
	return status, m
}

func (e *env) outflowState(path string) (string, string) {
	e.t.Helper()
	_, out := e.call("GET", path, e.account.Token, nil)
	data, _ := out.(map[string]any)["data"].(map[string]any)
	reason, _ := data["failureReason"].(map[string]any)
	code, _ := reason["failureCode"].(string)
	status, _ := data["status"].(string)
	return status, code
}

func failure(out map[string]any) string {
	reason, _ := out["failureReason"].(map[string]any)
	code, _ := reason["failureCode"].(string)
	return code
}

func (e *env) balance(op bank.Operator, kind bank.AccountKind, name string) int64 {
	e.t.Helper()
	a, err := e.books.FindAccount(e.ctx, op, kind, name, "XAF")
	if err != nil {
		e.t.Fatal(err)
	}
	return a.Balance
}

func TestPayoutCompletes(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 5000)
	if _, err := e.books.OpenCustomer(e.ctx, bank.MTN, "242061234567", "XAF", 0); err != nil {
		t.Fatal(err)
	}
	id := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b01"
	status, out := e.send("/v2/payouts", payoutBody(id, "242061234567", "MTN_MOMO_COG", "1500"))
	if status != http.StatusOK || out["status"] != "ACCEPTED" || out["payoutId"] != id || out["created"] == nil {
		t.Fatalf("payout: %d %v", status, out)
	}
	_, data := e.call("GET", "/v2/payouts/"+id, e.account.Token, nil)
	d := data.(map[string]any)["data"].(map[string]any)
	if d["status"] != "COMPLETED" || d["amount"] != "1500.00" || d["providerTransactionId"] == nil ||
		d["customerMessage"] != "Acme Shop" || d["depositId"] != nil {
		t.Fatalf("status data %v", d)
	}
	if got := e.balance(bank.MTN, bank.CustomerAccount, "242061234567"); got != 1500 {
		t.Fatalf("recipient has %d", got)
	}
	if got := e.balance(bank.MTN, bank.MerchantAccount, "pawapay:"+e.account.ID); got != 3485 { // 1500 and its 1% fee
		t.Fatalf("wallet has %d", got)
	}
	cbs := e.sent()
	if len(cbs) != 1 || cbs[0].body["payoutId"] != id || cbs[0].body["status"] != "COMPLETED" {
		t.Fatalf("callbacks %+v", cbs)
	}
	_, keys := e.call("GET", "/v2/public-key/http", e.account.Token, nil)
	block, _ := pem.Decode([]byte(keys.([]any)[0].(map[string]any)["key"].(string)))
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if !verify(t, pub.(*ecdsa.PublicKey), cbs[0]) {
		t.Fatal("payout callback signature does not verify")
	}
	if got, err := e.svc.Outcome(e.ctx, e.account.ID, id, "payout"); err != nil || got != report.Successful {
		t.Fatalf("outcome %q %v", got, err)
	}
	if status, out := e.send("/v2/payouts", payoutBody(id, "242061234567", "MTN_MOMO_COG", "1500")); status != 200 ||
		out["status"] != "DUPLICATE_IGNORED" {
		t.Fatalf("again: %d %v", status, out)
	}
	if e.balance(bank.MTN, bank.CustomerAccount, "242061234567") != 1500 {
		t.Fatal("a duplicate paid twice")
	}
}

func TestPayoutNeedsFunds(t *testing.T) {
	e := setup(t, acme())
	e.fund("AIRTEL_COG", 99)
	id := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b02"
	status, out := e.send("/v2/payouts", payoutBody(id, "242053456789", "MTN_MOMO_COG", "100"))
	if status != http.StatusOK || out["status"] != "ACCEPTED" {
		t.Fatalf("got %d %v", status, out)
	}
	if st, code := e.outflowState("/v2/payouts/" + id); st != "FAILED" || code != "PAWAPAY_WALLET_OUT_OF_FUNDS" {
		t.Fatalf("%s %s", st, code)
	}
	if cbs := e.sent(); len(cbs) != 1 || cbs[0].body["status"] != "FAILED" {
		t.Fatalf("callbacks %+v", cbs)
	}
}

// A payout still running holds its amount: the next one can't spend it.
func TestRunningPayoutHoldsItsAmount(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 1000)
	if _, out := e.send("/v2/payouts", payoutBody("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b03", "242063456129", "MTN_MOMO_COG", "800")); out["status"] != "ACCEPTED" {
		t.Fatalf("first %v", out)
	}
	e.send("/v2/payouts", payoutBody("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b04", "242063456789", "MTN_MOMO_COG", "800"))
	if st, code := e.outflowState("/v2/payouts/7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b04"); st != "FAILED" || code != "PAWAPAY_WALLET_OUT_OF_FUNDS" {
		t.Fatalf("second %s %s", st, code)
	}
}

func TestPayoutTestNumbers(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 10000)
	e.fund("AIRTEL_COG", 10000)
	for i, c := range []struct{ phone, provider, status, code string }{
		{"242063456789", "MTN_MOMO_COG", "COMPLETED", ""},
		{"242053456089", "AIRTEL_COG", "FAILED", "RECIPIENT_NOT_FOUND"},
		{"242063456119", "MTN_MOMO_COG", "FAILED", "UNSPECIFIED_FAILURE"},
		{"242053456129", "AIRTEL_COG", "IN_RECONCILIATION", ""},
	} {
		id := fmt.Sprintf("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0c%02d", i)
		if _, out := e.send("/v2/payouts", payoutBody(id, c.phone, c.provider, "100")); out["status"] != "ACCEPTED" {
			t.Fatalf("%s: %v", c.phone, out)
		}
		if st, code := e.outflowState("/v2/payouts/" + id); st != c.status || code != c.code {
			t.Errorf("%s: %s %s, want %s %s", c.phone, st, code, c.status, c.code)
		}
	}
	if cbs := e.sent(); len(cbs) != 3 {
		t.Fatalf("%d callbacks, want 3 (none for the one in reconciliation)", len(cbs))
	}
}

func TestPayoutToNoWalletFails(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 1000)
	id := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b05"
	if _, out := e.send("/v2/payouts", payoutBody(id, "242069999999", "MTN_MOMO_COG", "100")); out["status"] != "ACCEPTED" {
		t.Fatalf("%v", out)
	}
	if st, code := e.outflowState("/v2/payouts/" + id); st != "FAILED" || code != "RECIPIENT_NOT_FOUND" {
		t.Fatalf("%s %s", st, code)
	}
	if cbs := e.sent(); len(cbs) != 1 || cbs[0].body["status"] != "FAILED" {
		t.Fatalf("callbacks %+v", cbs)
	}
}

func TestPayoutChecks(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 1000)
	id := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b06"
	with := func(change func(map[string]any)) map[string]any {
		b := payoutBody(id, "242063456789", "MTN_MOMO_COG", "100")
		change(b)
		return b
	}
	for _, c := range []struct {
		name   string
		body   any
		status int
		code   string
	}{
		{"not json", "{", 400, "INVALID_INPUT"},
		{"no recipient", with(func(b map[string]any) { delete(b, "recipient") }), 400, "MISSING_PARAMETER"},
		{"payer is a deposit field", with(func(b map[string]any) { b["payer"] = b["recipient"] }), 400, "UNSUPPORTED_PARAMETER"},
		{"short id", with(func(b map[string]any) { b["payoutId"] = "abc" }), 400, "INVALID_PARAMETER"},
		{"short message", with(func(b map[string]any) { b["customerMessage"] = "Hi!" }), 400, "INVALID_PARAMETER"},
		{"not a provider code", with(func(b map[string]any) {
			b["recipient"] = map[string]any{"type": "MMO", "accountDetails": map[string]any{"phoneNumber": "242063456789", "provider": "mtn"}}
		}), 400, "INVALID_PARAMETER"},
		{"another country's provider", with(func(b map[string]any) {
			b["recipient"] = map[string]any{"type": "MMO", "accountDetails": map[string]any{"phoneNumber": "242063456789", "provider": "MTN_MOMO_ZMB"}}
		}), 200, "INVALID_PHONE_NUMBER"},
		{"decimals", with(func(b map[string]any) { b["amount"] = "10.5" }), 200, "INVALID_AMOUNT"},
		{"zero decimals", with(func(b map[string]any) { b["amount"] = "100.00" }), 200, "INVALID_AMOUNT"},
		{"no decimals after the point", with(func(b map[string]any) { b["amount"] = "100." }), 400, "INVALID_PARAMETER"},
		{"too much", with(func(b map[string]any) { b["amount"] = "1000001" }), 200, "AMOUNT_OUT_OF_BOUNDS"},
		{"dollars", with(func(b map[string]any) { b["currency"] = "USD" }), 200, "INVALID_CURRENCY"},
		{"short phone", with(func(b map[string]any) {
			b["recipient"] = map[string]any{"type": "MMO", "accountDetails": map[string]any{"phoneNumber": "24206345", "provider": "MTN_MOMO_COG"}}
		}), 200, "INVALID_PAYER_FORMAT"},
		{"other country's number", with(func(b map[string]any) {
			b["recipient"] = map[string]any{"type": "MMO", "accountDetails": map[string]any{"phoneNumber": "260963456789", "provider": "MTN_MOMO_COG"}}
		}), 200, "INVALID_PHONE_NUMBER"},
	} {
		status, out := e.send("/v2/payouts", c.body)
		if status != c.status || out["status"] != "REJECTED" || failure(out) != c.code || (out["payoutId"] == nil) != (c.code == "INVALID_INPUT") {
			t.Errorf("%s: %d %v, want %d %s", c.name, status, out, c.status, c.code)
		}
	}
	if _, out := e.send("/v2/payouts", with(func(b map[string]any) { b["customerMessage"] = "Thanks!" })); out["status"] != "ACCEPTED" {
		t.Fatalf("message with punctuation %v", out)
	}
}

func TestStuckPayoutIsEnqueuedUntilCancelled(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 1000)
	if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: "payout", Fault: faults.Stuck}); err != nil {
		t.Fatal(err)
	}
	id := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b07"
	e.send("/v2/payouts", payoutBody(id, "242063456789", "MTN_MOMO_COG", "600"))
	if st, _ := e.outflowState("/v2/payouts/" + id); st != "ENQUEUED" {
		t.Fatalf("status %s", st)
	}
	_, out := e.send("/v2/payouts/resend-callback/"+id, nil)
	if reason, _ := out["failureReason"].(map[string]any); failure(out) != "INVALID_STATE" ||
		reason["failureMessage"] != "Cannot resend callback as the payment is not in a final state." {
		t.Fatalf("resend of an enqueued payout %v", out)
	}
	if _, out := e.send("/v2/payouts/fail-enqueued/"+id, nil); out["status"] != "ACCEPTED" || out["payoutId"] != id {
		t.Fatalf("cancel %v", out)
	}
	if st, code := e.outflowState("/v2/payouts/" + id); st != "FAILED" || code != "MANUALLY_CANCELLED" {
		t.Fatalf("%s %s", st, code)
	}
	if cbs := e.sent(); len(cbs) != 1 || cbs[0].body["status"] != "FAILED" {
		t.Fatalf("callbacks %+v", cbs)
	}
	_, out = e.send("/v2/payouts/fail-enqueued/"+id, nil)
	reason, _ := out["failureReason"].(map[string]any)
	if failure(out) != "INVALID_STATE" || reason["failureMessage"] != "Payout is not enqueued. Only enqueued payouts can be cancelled." {
		t.Fatalf("second cancel %v", out)
	}
	// The amount held for the cancelled payout is free again.
	if _, out := e.send("/v2/payouts", payoutBody("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b08", "242063456789", "MTN_MOMO_COG", "900")); out["status"] != "ACCEPTED" {
		t.Fatalf("next payout %v", out)
	}
}

func TestPayoutResendAndNotFound(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 1000)
	missing := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b99"
	_, out := e.send("/v2/payouts/resend-callback/"+missing, nil)
	reason, _ := out["failureReason"].(map[string]any)
	if failure(out) != "NOT_FOUND" || reason["failureMessage"] != "Payment with this ID was not found." {
		t.Fatalf("resend unknown %v", out)
	}
	if _, out := e.call("GET", "/v2/payouts/"+missing, e.account.Token, nil); out.(map[string]any)["status"] != "NOT_FOUND" {
		t.Fatalf("status unknown %v", out)
	}
	id := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b09"
	e.send("/v2/payouts", payoutBody(id, "242063456789", "MTN_MOMO_COG", "100"))
	if _, out := e.send("/v2/payouts/resend-callback/"+id, nil); out["status"] != "ACCEPTED" {
		t.Fatalf("resend %v", out)
	}
	if cbs := e.sent(); len(cbs) != 2 {
		t.Fatalf("%d callbacks, want 2", len(cbs))
	}
}

func TestAmbiguousPayout(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 1000)
	if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: "payout", Fault: faults.Ambiguous,
		Delay: time.Minute}); err != nil {
		t.Fatal(err)
	}
	id := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b10"
	e.send("/v2/payouts", payoutBody(id, "242063456789", "MTN_MOMO_COG", "100"))
	if st, _ := e.outflowState("/v2/payouts/" + id); st != "IN_RECONCILIATION" {
		t.Fatalf("status %s", st)
	}
	if cbs := e.sent(); len(cbs) != 0 {
		t.Fatalf("callback during reconciliation %+v", cbs)
	}
	e.clock.Advance(61 * time.Second)
	if st, _ := e.outflowState("/v2/payouts/" + id); st != "COMPLETED" {
		t.Fatalf("status %s", st)
	}
	if cbs := e.sent(); len(cbs) != 1 {
		t.Fatalf("%d callbacks", len(cbs))
	}
}

func TestAmbiguousPayoutToNoWalletFailsAtOnce(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 1000)
	if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: "payout", Fault: faults.Ambiguous,
		Delay: time.Minute}); err != nil {
		t.Fatal(err)
	}
	id := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b11"
	e.send("/v2/payouts", payoutBody(id, "242069999999", "MTN_MOMO_COG", "100"))
	if st, code := e.outflowState("/v2/payouts/" + id); st != "FAILED" || code != "RECIPIENT_NOT_FOUND" {
		t.Fatalf("%s %s", st, code)
	}
	if cbs := e.sent(); len(cbs) != 1 || cbs[0].body["status"] != "FAILED" {
		t.Fatalf("callbacks %+v", cbs)
	}
}

func TestBulkPayouts(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 1000)
	ok, bad := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b11", "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b12"
	status, out := e.call("POST", "/v2/payouts/bulk", e.account.Token, []any{
		payoutBody(ok, "242063456789", "MTN_MOMO_COG", "100"),
		payoutBody(bad, "242063456789", "MTN_MOMO_COG", "5000"),
	})
	list, _ := out.([]any)
	if status != http.StatusOK || len(list) != 2 {
		t.Fatalf("bulk %d %v", status, out)
	}
	first, second := list[0].(map[string]any), list[1].(map[string]any)
	if first["payoutId"] != ok || first["status"] != "ACCEPTED" || second["payoutId"] != bad ||
		second["status"] != "ACCEPTED" {
		t.Fatalf("results %v", list)
	}
	if st, _ := e.outflowState("/v2/payouts/" + ok); st != "COMPLETED" {
		t.Fatalf("status %s", st)
	}
	if status, out := e.call("POST", "/v2/payouts/bulk", e.account.Token, payoutBody(ok, "242063456789", "MTN_MOMO_COG", "1")); status != 400 ||
		out.(map[string]any)["payoutId"] == nil {
		t.Fatalf("an object, not a list: %d %v", status, out)
	}
	if status, out := e.call("POST", "/v2/payouts/bulk", e.account.Token, []any{}); status != 500 ||
		failure(out.(map[string]any)) != "UNKNOWN_ERROR" || out.(map[string]any)["payoutId"] != nil {
		t.Fatalf("empty list: %d %v", status, out)
	}
	if status, _ := e.call("POST", "/v2/payouts/bulk", e.account.Token, "null"); status != 400 {
		t.Fatalf("null: %d", status)
	}
	var journaled []string
	rows, err := e.books.DB().QueryContext(e.ctx, `SELECT reference || ' ' || outcome FROM report_calls
		WHERE operation = 'payout' AND path = '/v2/payouts/bulk' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		journaled = append(journaled, r)
	}
	if want := []string{ok + " pending", bad + " pending"}; !slices.Equal(journaled, want) {
		t.Fatalf("journaled %v, want %v", journaled, want)
	}
	many := make([]any, 21)
	for i := range many {
		many[i] = payoutBody(fmt.Sprintf("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0d%02d", i), "242063456789", "MTN_MOMO_COG", "1")
	}
	if status, out := e.call("POST", "/v2/payouts/bulk", e.account.Token, many); status != 200 || len(out.([]any)) != 21 {
		t.Fatalf("21 payouts: %d %v", status, out)
	}
}

func TestPayoutWithRevokedTokenEchoesItsID(t *testing.T) {
	e := setup(t, acme())
	id := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b13"
	status, out := e.call("POST", "/v2/payouts", "wrong", payoutBody(id, "242063456789", "MTN_MOMO_COG", "100"))
	m := out.(map[string]any)
	if status != http.StatusUnauthorized || m["payoutId"] != id || m["status"] != "REJECTED" || m["depositId"] != nil {
		t.Fatalf("got %d %v", status, out)
	}
	status, out = e.call("GET", "/v2/refunds/"+id, "wrong", nil)
	if m := out.(map[string]any); status != http.StatusUnauthorized || m["refundId"] != id || m["status"] != nil {
		t.Fatalf("got %d %v", status, out)
	}
}

func refundBody(id, depositID, amount string) map[string]any {
	return map[string]any{"refundId": id, "depositId": depositID, "amount": amount, "currency": "XAF"}
}

func TestRefundsUpToTheDeposit(t *testing.T) {
	e := setup(t, acme())
	dep := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0e01"
	e.deposit(dep, "242063456789", "MTN_MOMO_COG", "1000")
	e.fund("MTN_MOMO_COG", 50) // the deposit's fee and the refunds': a full refund pays back more than came in
	payerBefore := e.balance(bank.MTN, bank.CustomerAccount, "242063456789")
	first := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0e02"
	if _, out := e.send("/v2/refunds", refundBody(first, dep, "400")); out["status"] != "ACCEPTED" || out["refundId"] != first {
		t.Fatalf("refund %v", out)
	}
	_, data := e.call("GET", "/v2/refunds/"+first, e.account.Token, nil)
	d := data.(map[string]any)["data"].(map[string]any)
	recipient := d["recipient"].(map[string]any)["accountDetails"].(map[string]any)
	if d["status"] != "COMPLETED" || d["refundId"] != first || d["amount"] != "400.00" || recipient["phoneNumber"] != "242063456789" {
		t.Fatalf("refund data %v", d)
	}
	if got := e.balance(bank.MTN, bank.CustomerAccount, "242063456789"); got != payerBefore+400 {
		t.Fatalf("payer has %d, had %d", got, payerBefore)
	}
	if _, out := e.send("/v2/refunds", refundBody("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0e03", dep, "700")); failure(out) != "INVALID_AMOUNT" ||
		out["failureReason"].(map[string]any)["failureMessage"] != "The requested refund amount '700' is more than the refundable part of the original deposit '600'" {
		t.Fatalf("over refund %v", out)
	}
	if _, out := e.send("/v2/refunds", refundBody("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0e04", dep, "600")); out["status"] != "ACCEPTED" {
		t.Fatalf("rest %v", out)
	}
	if _, out := e.send("/v2/refunds", refundBody("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0e05", dep, "1")); failure(out) != "INVALID_STATE" {
		t.Fatalf("after full refund %v", out)
	}
	cbs := e.sent()
	if len(cbs) != 3 || cbs[1].body["refundId"] != first {
		t.Fatalf("callbacks %+v", cbs)
	}
	target, found, err := e.svc.RefundTarget(e.ctx, e.account.ID, dep)
	if err != nil || !found || target.Amount != "1000" || target.Operation != "deposit" {
		t.Fatalf("target %+v %v %v", target, found, err)
	}
}

func TestRefundChecks(t *testing.T) {
	e := setup(t, acme())
	done, waiting := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0f01", "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0f02"
	e.deposit(done, "242063456789", "MTN_MOMO_COG", "1000")
	if _, err := e.books.OpenCustomer(e.ctx, bank.MTN, "242061234567", "XAF", 5000); err != nil {
		t.Fatal(err)
	}
	e.deposit(waiting, "242061234567", "MTN_MOMO_COG", "1000")
	unknown := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0f99"
	for _, c := range []struct {
		name   string
		body   any
		status int
		code   string
	}{
		{"no deposit id", map[string]any{"refundId": "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0f10", "amount": "1", "currency": "XAF"}, 400, "MISSING_PARAMETER"},
		{"recipient is a payout field", map[string]any{"refundId": "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0f10", "depositId": done,
			"amount": "1", "currency": "XAF", "recipient": map[string]any{}}, 400, "UNSUPPORTED_PARAMETER"},
		{"unknown deposit", refundBody("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0f11", unknown, "1"), 200, "DEPOSIT_NOT_FOUND"},
		{"deposit still waiting", refundBody("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0f12", waiting, "1"), 200, "DEPOSIT_NOT_COMPLETED"},
		{"other currency", map[string]any{"refundId": "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0f13", "depositId": done,
			"amount": "1", "currency": "EUR"}, 200, "INVALID_CURRENCY"},
	} {
		status, out := e.send("/v2/refunds", c.body)
		if status != c.status || out["status"] != "REJECTED" || failure(out) != c.code || out["refundId"] == nil {
			t.Errorf("%s: %d %v, want %d %s", c.name, status, out, c.status, c.code)
		}
	}
	if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: "refund", Fault: faults.Stuck, Times: 1}); err != nil {
		t.Fatal(err)
	}
	stuck := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0f14"
	e.send("/v2/refunds", refundBody(stuck, done, "100"))
	if _, out := e.send("/v2/refunds", refundBody("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0f15", done, "100")); failure(out) != "REFUND_IN_PROGRESS" {
		t.Fatalf("second refund while one runs %v", out)
	}
	_, out := e.send("/v2/refunds/fail-enqueued/"+stuck, nil)
	if out["status"] != "ACCEPTED" || out["refundId"] != stuck {
		t.Fatalf("cancel %v", out)
	}
	if st, code := e.outflowState("/v2/refunds/" + stuck); st != "FAILED" || code != "MANUALLY_CANCELLED" {
		t.Fatalf("%s %s", st, code)
	}
	if _, out := e.send("/v2/refunds", refundBody("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0f16", done, "1000")); out["status"] != "ACCEPTED" {
		t.Fatalf("refund after the cancelled one %v", out)
	}
}

func TestPayoutDescribedOnThePhone(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 1000)
	id := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b14"
	e.send("/v2/payouts", payoutBody(id, "242063456789", "MTN_MOMO_COG", "100"))
	history, err := e.books.History(e.ctx, bank.MTN, "242063456789", 10)
	if err != nil || len(history) == 0 {
		t.Fatalf("history %v %v", history, err)
	}
	who, _, err := e.svc.Phone(bank.MTN).Describe(e.ctx, history[0])
	if err != nil || who != "Acme Shop" {
		t.Fatalf("describe %q %v", who, err)
	}
}

func TestPayoutDrawsOnTheOneWallet(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 1000)
	id := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b41"
	if _, out := e.send("/v2/payouts", payoutBody(id, "242053456789", "AIRTEL_COG", "300")); out["status"] != "ACCEPTED" {
		t.Fatalf("payout %v", out)
	}
	if st, code := e.outflowState("/v2/payouts/" + id); st != "COMPLETED" {
		t.Fatalf("%s %s", st, code)
	}
	balances, err := e.svc.Balances(e.ctx, e.account.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range balances {
		if want := map[bank.Operator]int64{bank.MTN: 697, bank.Airtel: 0}[b.Operator]; b.Balance != want {
			t.Errorf("%s half %d, want %d", b.Operator, b.Balance, want)
		}
	}
	if err := e.books.Check(e.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPayoutTheWalletCantPayTheFeeOfFails(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 100)
	id := "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b42"
	if _, out := e.send("/v2/payouts", payoutBody(id, "242063456789", "MTN_MOMO_COG", "100")); out["status"] != "ACCEPTED" {
		t.Fatalf("payout %v", out)
	}
	if st, code := e.outflowState("/v2/payouts/" + id); st != "FAILED" || code != "PAWAPAY_WALLET_OUT_OF_FUNDS" {
		t.Fatalf("%s %s", st, code)
	}
	if got := e.balance(bank.MTN, bank.MerchantAccount, "pawapay:"+e.account.ID); got != 100 {
		t.Fatalf("wallet has %d", got)
	}
	if cbs := e.sent(); len(cbs) != 1 || cbs[0].body["status"] != "FAILED" {
		t.Fatalf("callbacks %+v", cbs)
	}
}

func TestWalletBalancesLessRunningPayouts(t *testing.T) {
	e := setup(t, acme())
	e.fund("MTN_MOMO_COG", 1000)
	e.fund("AIRTEL_COG", 50)
	if _, out := e.send("/v2/payouts", payoutBody("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b31", "242063456129", "MTN_MOMO_COG", "300")); out["status"] != "ACCEPTED" {
		t.Fatalf("payout %v", out)
	}
	status, out := e.call("GET", "/v2/wallet-balances", e.account.Token, nil)
	want := `{"balances":[{"balance":"750","country":"COG","currency":"XAF","provider":""}]}`
	if got, _ := json.Marshal(out); status != http.StatusOK || string(got) != want {
		t.Fatalf("got %d %s", status, got)
	}
	if _, out := e.call("GET", "/v2/wallet-balances?country=COG", e.account.Token, nil); len(out.(map[string]any)["balances"].([]any)) != 1 {
		t.Fatalf("COG %v", out)
	}
	if _, out := e.call("GET", "/v2/wallet-balances?country=ZMB", e.account.Token, nil); len(out.(map[string]any)["balances"].([]any)) != 0 {
		t.Fatalf("ZMB %v", out)
	}
	if status, _ := e.call("GET", "/v2/wallet-balances", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("no token %d", status)
	}
}

// TestWalletKeepsHundredths follows the sandbox's wallet: 4% of 105 is 4.20 and 1% of 98 is 0.98,
// and a payout whose amount and fee the hundredths no longer cover fails though the bank's whole
// francs would pay it.
func TestWalletKeepsHundredths(t *testing.T) {
	e := setup(t, acme())
	balance := func() string {
		t.Helper()
		_, out := e.call("GET", "/v2/wallet-balances", e.account.Token, nil)
		return out.(map[string]any)["balances"].([]any)[0].(map[string]any)["balance"].(string)
	}
	e.deposit("3f1c2a52-5f8a-4a33-9a4c-1f0e6c1b0c01", "242063456789", "MTN_MOMO_COG", "105")
	if got := balance(); got != "100.8" {
		t.Fatalf("after the deposit %q", got)
	}
	pay := func(id, amount string) {
		t.Helper()
		if _, out := e.send("/v2/payouts", payoutBody(id, "242063456789", "MTN_MOMO_COG", amount)); out["status"] != "ACCEPTED" {
			t.Fatalf("payout %s %v", amount, out)
		}
		e.sent()
	}
	pay("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0c05", "100")
	if st, code := e.outflowState("/v2/payouts/7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0c05"); st != "FAILED" || code != "PAWAPAY_WALLET_OUT_OF_FUNDS" {
		t.Fatalf("100 and its fee of 100.8: %s %s", st, code)
	}
	pay("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0c02", "98")
	if got := balance(); got != "1.82" {
		t.Fatalf("after the payout %q", got)
	}
	pay("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0c03", "2")
	if st, code := e.outflowState("/v2/payouts/7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0c03"); st != "FAILED" || code != "PAWAPAY_WALLET_OUT_OF_FUNDS" {
		t.Fatalf("2 of 1.82: %s %s", st, code)
	}
	pay("7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0c04", "1")
	if got := balance(); got != "0.81" {
		t.Fatalf("after 1 paid out %q", got)
	}
	if got := e.balance(bank.MTN, bank.MerchantAccount, "pawapay:"+e.account.ID); got != 2 {
		t.Fatalf("bank wallet has %d", got)
	}
}

func TestActiveConfListsPayoutsAndRefunds(t *testing.T) {
	e := setup(t, acme())
	types := func(query string) []string {
		t.Helper()
		_, out := e.call("GET", "/v2/active-conf"+query, e.account.Token, nil)
		countries, _ := out.(map[string]any)["countries"].([]any)
		if len(countries) == 0 {
			return nil
		}
		prov := countries[0].(map[string]any)["providers"].([]any)[0].(map[string]any)
		if prov["nameDisplayedToCustomer"] != "PAWAPAY" {
			t.Fatalf("name %v", prov["nameDisplayedToCustomer"])
		}
		ops := prov["currencies"].([]any)[0].(map[string]any)["operationTypes"].(map[string]any)
		var names []string
		for name, conf := range ops {
			c := conf.(map[string]any)
			if name != "DEPOSIT" && (c["minAmount"] != "10" || c["maxAmount"] != "1500000" || c["authType"] != nil) {
				t.Fatalf("%s %v", name, c)
			}
			names = append(names, name)
		}
		slices.Sort(names)
		return names
	}
	if got := types(""); !slices.Equal(got, []string{"DEPOSIT", "PAYOUT", "REFUND"}) {
		t.Fatalf("all %v", got)
	}
	if got := types("?operationType=REFUND"); !slices.Equal(got, []string{"REFUND"}) {
		t.Fatalf("refund %v", got)
	}
	if got := types("?operationType=REMITTANCE"); got != nil {
		t.Fatalf("remittance %v", got)
	}
}

func TestFaultAnswersNameThePayoutOrRefundID(t *testing.T) {
	e := setup(t, acme())
	for _, c := range []struct{ operation, path, key string }{
		{"payout", "/v2/payouts", "payoutId"}, {"refund", "/v2/refunds", "refundId"},
	} {
		if _, err := e.rules.Add(e.ctx, faults.Rule{Operator: "pawapay", Operation: c.operation, Fault: faults.Maintenance, Times: 1}); err != nil {
			t.Fatal(err)
		}
		status, out := e.send(c.path, map[string]any{})
		if status != http.StatusServiceUnavailable || out[c.key] == nil || out["depositId"] != nil {
			t.Errorf("%s: %d %v", c.path, status, out)
		}
	}
}
