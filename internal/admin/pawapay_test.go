package admin_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/pawapay"
)

func TestPawapayRoutesTakeTheOwnersWorkspaceToken(t *testing.T) {
	ctx := context.Background()
	o := owners{}
	e := setup(t, "", o)
	mine, err := e.pawapay.CreateAccount(ctx, pawapay.Account{Name: "mine"})
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := e.pawapay.CreateAccount(ctx, pawapay.Account{Name: "theirs"})
	if err != nil {
		t.Fatal(err)
	}
	o["ws pawapay "+mine.ID] = true
	ws := map[string]string{"Authorization": "Bearer ws"}
	fund := map[string]string{"provider": "MTN_MOMO_COG", "amount": "1000"}

	if status, out := e.call(http.MethodPost, "/_mbongo/pawapay/"+mine.ID+"/fund", ws, fund); status != http.StatusOK || out["balance"] != "1000" {
		t.Errorf("own account: %d %v", status, out)
	}
	if status, _ := e.call(http.MethodPost, "/_mbongo/pawapay/"+theirs.ID+"/fund", ws, fund); status != http.StatusUnauthorized {
		t.Errorf("another account: %d", status)
	}
	if status, _ := e.call(http.MethodPost, "/_mbongo/pawapay/"+mine.ID+"/deposits/nope/approve", ws, nil); status != http.StatusNotFound {
		t.Errorf("approve an unknown deposit: %d", status)
	}
	if status, _ := e.call(http.MethodPost, "/_mbongo/pawapay/accounts", ws, map[string]string{"name": "x"}); status != http.StatusNotFound {
		t.Errorf("a workspace token makes accounts: %d", status)
	}
}

func TestPawapayRulesAndReportsTakeTheWorkspaceToken(t *testing.T) {
	ctx := context.Background()
	o := owners{}
	e := setup(t, "", o)
	mine, err := e.pawapay.CreateAccount(ctx, pawapay.Account{Name: "mine"})
	if err != nil {
		t.Fatal(err)
	}
	o["ws pawapay "+mine.ID] = true
	ws := map[string]string{"Authorization": "Bearer ws"}
	scope := map[string]string{"operator": "pawapay", "client": mine.ID}

	rule := map[string]string{"operator": "pawapay", "client": mine.ID, "operation": "deposit", "fault": "stuck"}
	if status, out := e.call(http.MethodPost, "/_mbongo/rules", ws, rule); status != http.StatusCreated {
		t.Errorf("rule: %d %v", status, out)
	}
	if status, out := e.call(http.MethodPost, "/_mbongo/report/runs", ws, scope); status != http.StatusCreated {
		t.Errorf("run: %d %v", status, out)
	}

	if _, err := e.pawapay.Fund(ctx, mine.ID, "MTN_MOMO_COG", 5000); err != nil {
		t.Fatal(err)
	}
	if _, err := e.books.OpenCustomer(ctx, bank.MTN, "242061234567", "XAF", 0); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b01", "7a1c2a52-5f8a-4a33-9a4c-1f0e6c1b0b02"} {
		body := map[string]any{"payoutId": id, "amount": "100", "currency": "XAF", "clientReferenceId": "order-1",
			"recipient": map[string]any{"type": "MMO", "accountDetails": map[string]any{"phoneNumber": "242061234567", "provider": "MTN_MOMO_COG"}}}
		if status, out := e.call(http.MethodPost, "/v2/payouts", map[string]string{"Authorization": "Bearer " + mine.Token}, body); status != http.StatusOK {
			t.Fatalf("payout: %d %v", status, out)
		}
	}
	e.pawapay.Wait()
	status, out := e.call(http.MethodGet, "/_mbongo/report?operator=pawapay&client="+mine.ID, ws, nil)
	if status != http.StatusOK || !hasFinding(out, "order_paid_twice") {
		t.Fatalf("report: %d %v", status, out)
	}
}

func hasFinding(report map[string]any, check string) bool {
	clients, _ := report["clients"].([]any)
	for _, c := range clients {
		findings, _ := c.(map[string]any)["findings"].([]any)
		for _, f := range findings {
			if f.(map[string]any)["check"] == check {
				return true
			}
		}
	}
	return false
}
