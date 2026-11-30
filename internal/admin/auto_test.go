package admin_test

import (
	"encoding/base64"
	"net/http"
	"testing"
)

func TestAutoApproveSaysYesForTheMTNCustomer(t *testing.T) {
	e := setup(t, adminToken)
	_, sub := e.admin("/_mbongo/mtn/subscriptions", map[string]string{"product": "collection"})
	key := sub["subscriptionKey"].(string)
	user := func(auto bool) map[string]string {
		_, u := e.admin("/_mbongo/mtn/api-users", map[string]any{"subscriptionKey": key, "providerCallbackHost": "acme.example",
			"targetEnvironment": "mtncongo", "autoApprove": auto})
		basic := base64.StdEncoding.EncodeToString([]byte(u["apiUser"].(string) + ":" + u["apiKey"].(string)))
		_, tok := e.call(http.MethodPost, "/collection/token/", map[string]string{"Authorization": "Basic " + basic,
			"Ocp-Apim-Subscription-Key": key}, nil)
		return map[string]string{"Authorization": "Bearer " + tok["access_token"].(string), "Ocp-Apim-Subscription-Key": key,
			"X-Target-Environment": "mtncongo"}
	}
	for _, phone := range []string{"242061111111", "242062222222"} {
		e.admin("/_mbongo/customers", map[string]string{"operator": "mtn", "phone": phone, "currency": "XAF", "balance": "5000"})
	}
	pay := func(h map[string]string, ref, phone, amount string) string {
		h["X-Reference-Id"] = ref
		if status, _ := e.call(http.MethodPost, "/collection/v1_0/requesttopay", h, map[string]any{"amount": amount, "currency": "XAF",
			"externalId": ref, "payer": map[string]string{"partyIdType": "MSISDN", "partyId": phone}}); status != http.StatusAccepted {
			t.Fatalf("request to pay %s: %d", ref, status)
		}
		_, got := e.call(http.MethodGet, "/collection/v1_0/requesttopay/"+ref, h, nil)
		return got["status"].(string)
	}

	auto, manual := user(true), user(false)
	if got := pay(auto, "11111111-1111-4111-8111-111111111111", "242061111111", "2000"); got != "SUCCESSFUL" {
		t.Errorf("auto-approved: %s", got)
	}
	if got := pay(auto, "22222222-2222-4222-8222-222222222222", "242061111111", "9000"); got != "FAILED" {
		t.Errorf("auto-approved without enough money: %s", got)
	}
	if got := pay(manual, "33333333-3333-4333-8333-333333333333", "242062222222", "1000"); got != "PENDING" {
		t.Errorf("without auto-approve: %s", got)
	}
	e.admin("/_mbongo/rules", map[string]string{"operator": "mtn", "operation": "requesttopay", "fault": "stuck"})
	if got := pay(auto, "44444444-4444-4444-8444-444444444444", "242061111111", "1000"); got != "PENDING" {
		t.Errorf("a stuck rule must win over auto-approve: %s", got)
	}
}

func TestAutoApproveSaysYesForTheAirtelCustomer(t *testing.T) {
	e := setup(t, adminToken)
	e.admin("/_mbongo/customers", map[string]string{"operator": "airtel", "phone": "055000001", "currency": "XAF", "balance": "1000"})
	status := func(auto bool, id string) string {
		_, app := e.admin("/_mbongo/airtel/apps", map[string]any{"name": "Acme", "autoApprove": auto})
		_, tok := e.call(http.MethodPost, "/auth/oauth2/token", nil, map[string]string{
			"client_id": app["clientId"].(string), "client_secret": app["clientSecret"].(string), "grant_type": "client_credentials"})
		h := map[string]string{"Authorization": "Bearer " + tok["access_token"].(string), "X-Country": "CG", "X-Currency": "XAF"}
		e.call(http.MethodPost, "/merchant/v1/payments/", h, map[string]any{"reference": "r",
			"subscriber": map[string]string{"msisdn": "055000001"}, "transaction": map[string]any{"amount": 400, "id": id}})
		_, s := e.call(http.MethodGet, "/standard/v1/payments/"+id, h, nil)
		return s["data"].(map[string]any)["transaction"].(map[string]any)["status"].(string)
	}
	if got := status(true, "auto-1"); got != "TS" {
		t.Errorf("auto-approved: %s", got)
	}
	if got := status(false, "manual-1"); got == "TS" {
		t.Errorf("approved without the customer: %s", got)
	}
}
