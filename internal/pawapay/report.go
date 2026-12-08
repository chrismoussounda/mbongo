package pawapay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/chrismoussounda/mbongo/internal/report"
)

// describe tells the journal which deposit a call was about and what its answer said.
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
		if e.Status == http.StatusOK {
			switch answer.Status {
			case "ACCEPTED":
				c.Outcome = report.Pending
			case "REJECTED":
				c.Outcome = report.Refused
			}
		}
	}
	return c
}

// seenAs maps pawaPay's statuses to the journal's; IN_RECONCILIATION is still pending for the merchant.
func seenAs(status string) string {
	switch status {
	case "ACCEPTED", "PROCESSING", "IN_RECONCILIATION":
		return report.Pending
	case "COMPLETED":
		return report.Successful
	case "FAILED":
		return report.Failed
	}
	return ""
}

func (s *Service) Outcome(ctx context.Context, accountID, id, _ string) (string, error) {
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

// RefundTarget finds nothing: Mbongo's pawaPay has no refunds yet.
func (s *Service) RefundTarget(context.Context, string, string) (report.Target, bool, error) {
	return report.Target{}, false, nil
}

func (s *Service) ClientName(ctx context.Context, accountID string) (string, error) {
	a, err := s.store.account(ctx, accountID)
	if errors.Is(err, ErrNotFound) {
		return "", nil
	}
	return a.Name, err
}
