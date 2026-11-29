package phone

import (
	"context"
	"strings"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/i18n"
)

// settled writes the SMS the operator sends the customer when a transaction ends.
func (s *Service) settled(ctx context.Context, t bank.Transaction) {
	ops, ok := s.operators[t.Operator]
	if !ok {
		return
	}
	who, ref, err := ops.Describe(ctx, t)
	if err != nil {
		s.logger.Error("sms", "transaction", t.ID, "err", err)
		return
	}
	balance := ""
	if wallets, err := s.books.Wallets(ctx, t.Operator, t.Phone); err == nil {
		for _, w := range wallets {
			if w.Currency == t.Currency {
				balance = smsAmount(w.Balance, w.Currency)
			}
		}
	}
	text, ok := smsText(t, who, ref, balance)
	if !ok {
		return
	}
	if err := s.store.addSMS(ctx, message{Operator: t.Operator, Number: t.Phone, Sender: senderName(t.Operator),
		Body: i18n.FR.T(text.Msg, text.Args...), BodyEN: text.String(), At: s.books.Clock().Now()}); err != nil {
		s.logger.Error("sms", "transaction", t.ID, "err", err)
	}
}

// smsText is false when the customer would get no SMS: a payout that never reached them. The
// operators write in French; the English is for the page in English.
func smsText(t bank.Transaction, who, ref, balance string) (i18n.Phrase, bool) {
	amount := smsAmount(t.Amount, t.Currency)
	if t.Kind == bank.Payout {
		if t.Status != bank.Successful {
			return i18n.Phrase{}, false
		}
		return i18n.P("You received %s from %s. New balance: %s. Ref: %s.", amount, who, balance, ref), true
	}
	switch t.Status {
	case bank.Successful:
		return i18n.P("You paid %s to %s. Fee: 0 FCFA. New balance: %s. Ref: %s.", amount, who, balance, ref), true
	case bank.Expired:
		return i18n.P("The payment request of %s from %s expired without an answer.", amount, who), true
	}
	switch t.Reason {
	case bank.ReasonRefused:
		return i18n.P("You refused the payment of %s asked by %s.", amount, who), true
	case bank.ReasonNotEnoughFunds:
		return i18n.P("Payment of %s to %s failed: not enough money. Balance: %s.", amount, who, balance), true
	}
	return i18n.P("Payment of %s to %s failed.", amount, who), true
}

// smsAmount writes 5000 francs as "5 000 FCFA", as the operators' SMS do.
func smsAmount(minor int64, currency string) string {
	s := strings.ReplaceAll(amount(minor, currency), " ", " ")
	if currency == "XAF" || currency == "XOF" {
		return strings.TrimSuffix(s, currency) + "FCFA"
	}
	return s
}

func senderName(op bank.Operator) string {
	if op == bank.Airtel {
		return "AirtelMoney"
	}
	return "MoMo"
}
