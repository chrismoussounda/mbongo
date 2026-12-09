package pawapay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/chrismoussounda/mbongo/internal/report"
)

// describe tells the journal which payment a call was about and what its answer said.
func (s *Service) describe(ctx context.Context, e report.Exchange) report.Call {
	r := e.Request
	token, _ := bearer(r)
	c := report.Call{Token: report.Fingerprint(token)}
	if a, err := s.store.accountByToken(ctx, token); err == nil {
		c.Client = a.ID
	} else {
		c.Client = s.journal.ClientOf(ctx, "pawapay", c.Token)
	}
	var answer struct {
		Status string `json:"status"`
		Data   struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	_ = json.Unmarshal(e.Answer, &answer)
	switch {
	case r.Method == http.MethodGet && r.PathValue("id") != "":
		c.Reference = r.PathValue("id")
		if answer.Status == "FOUND" {
			c.Outcome = seenAs(answer.Data.Status)
		}
	case r.PathValue("id") != "":
		c.Reference = r.PathValue("id")
	case r.URL.Path == "/v2/payouts", r.URL.Path == "/v2/refunds":
		describeOutflow(&c, e.Body, e.Status, answer.Status)
	case r.URL.Path == "/v2/payouts/bulk":
		var items []json.RawMessage
		_ = json.Unmarshal(e.Body, &items)
		var answers []struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(e.Answer, &answers)
		for i, raw := range items {
			item := report.Call{Operation: payoutKind.name}
			status := ""
			if i < len(answers) {
				status = answers[i].Status
			}
			describeOutflow(&item, raw, e.Status, status)
			c.Items = append(c.Items, item)
		}
	case r.URL.Path == "/v2/deposits":
		var in struct {
			DepositID         string          `json:"depositId"`
			Amount            json.RawMessage `json:"amount"`
			Currency          string          `json:"currency"`
			ClientReferenceID string          `json:"clientReferenceId"`
			Payer             payer           `json:"payer"`
		}
		if json.Unmarshal(e.Body, &in) != nil {
			return c
		}
		amount, _ := amountText(in.Amount)
		c.Reference, c.Order, c.Amount, c.Currency = in.DepositID, in.ClientReferenceID, amount, in.Currency
		c.Phone = in.Payer.AccountDetails.PhoneNumber
		c.Outcome = initiated(e.Status, answer.Status)
	}
	return c
}

func describeOutflow(c *report.Call, body []byte, httpStatus int, status string) {
	var in struct {
		PayoutID          string          `json:"payoutId"`
		RefundID          string          `json:"refundId"`
		DepositID         string          `json:"depositId"`
		Amount            json.RawMessage `json:"amount"`
		Currency          string          `json:"currency"`
		ClientReferenceID string          `json:"clientReferenceId"`
		Recipient         payer           `json:"recipient"`
	}
	if json.Unmarshal(body, &in) != nil {
		return
	}
	amount, _ := amountText(in.Amount)
	c.Reference, c.Order, c.Amount, c.Currency = in.PayoutID+in.RefundID, in.ClientReferenceID, amount, in.Currency
	c.RefundOf, c.Phone = in.DepositID, in.Recipient.AccountDetails.PhoneNumber
	c.Outcome = initiated(httpStatus, status)
}

func initiated(httpStatus int, status string) string {
	if httpStatus != http.StatusOK {
		return ""
	}
	switch status {
	case "ACCEPTED":
		return report.Pending
	case "REJECTED":
		return report.Refused
	}
	return ""
}

// seenAs maps pawaPay's statuses to the journal's; ENQUEUED and IN_RECONCILIATION are still pending for the merchant.
func seenAs(status string) string {
	switch status {
	case "ACCEPTED", "ENQUEUED", "PROCESSING", "IN_RECONCILIATION":
		return report.Pending
	case "COMPLETED":
		return report.Successful
	case "FAILED":
		return report.Failed
	}
	return ""
}

func (s *Service) Outcome(ctx context.Context, accountID, id, operation string) (string, error) {
	if operation == payoutKind.name || operation == refundKind.name {
		k := payoutKind
		if operation == refundKind.name {
			k = refundKind
		}
		p, err := s.store.payout(ctx, k, accountID, id)
		if errors.Is(err, ErrNotFound) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		status, _, err := s.payoutState(ctx, p)
		return seenAs(status), err
	}
	d, err := s.store.deposit(ctx, accountID, id)
	if errors.Is(err, ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	status, _, err := s.state(ctx, d)
	return seenAs(status), err
}

func (s *Service) RefundTarget(ctx context.Context, accountID, depositID string) (report.Target, bool, error) {
	d, err := s.store.deposit(ctx, accountID, depositID)
	if errors.Is(err, ErrNotFound) {
		return report.Target{}, false, nil
	}
	if err != nil {
		return report.Target{}, false, err
	}
	return report.Target{Reference: d.ID, Operation: depositKind.name, Amount: strconv.FormatInt(d.Amount, 10), Currency: d.Currency}, true, nil
}

func (s *Service) ClientName(ctx context.Context, accountID string) (string, error) {
	a, err := s.store.account(ctx, accountID)
	if errors.Is(err, ErrNotFound) {
		return "", nil
	}
	return a.Name, err
}
