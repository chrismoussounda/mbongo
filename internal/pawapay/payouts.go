package pawapay

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/faults"
)

// kind is one way pawaPay moves money; each has its own ids, paths and messages.
type kind struct{ name, plural, idKey, label string }

var (
	depositKind = kind{"deposit", "deposits", "depositId", "Deposit"}
	payoutKind  = kind{"payout", "payouts", "payoutId", "Payout"}
	refundKind  = kind{"refund", "refunds", "refundId", "Refund"}
)

func kindOfPath(path string) kind {
	switch {
	case strings.HasPrefix(path, "/v2/payouts"):
		return payoutKind
	case strings.HasPrefix(path, "/v2/refunds"):
		return refundKind
	}
	return depositKind
}

func (k kind) ref(id string) *ref { return &ref{k.idKey, id} }

// providerPattern is the shape of a pawaPay provider code; one Mbongo doesn't run is another country's.
var providerPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// The sandbox's payout test numbers, the same prefixes as its deposit ones.
var payoutOutcomes = map[string]string{
	"089": "RECIPIENT_NOT_FOUND", "119": "UNSPECIFIED_FAILURE", "129": "IN_RECONCILIATION", "789": "COMPLETED",
}

func payoutOutcome(phone string) (string, bool) {
	if !strings.HasPrefix(phone, "242063456") && !strings.HasPrefix(phone, "242053456") || len(phone) != 12 {
		return "", false
	}
	o, ok := payoutOutcomes[phone[9:]]
	return o, ok
}

var payoutFailureMessages = map[string]string{
	"RECIPIENT_NOT_FOUND":         "The customer does not have an account with the provider.",
	"PAWAPAY_WALLET_OUT_OF_FUNDS": "Your pawaPay wallet does not have enough funds for this payment. Please top up your wallet.",
	"MANUALLY_CANCELLED":          "The payment was cancelled while it was enqueued.",
}

func payoutFailureMessage(code, providerCode string) string {
	if m, ok := payoutFailureMessages[code]; ok {
		return m
	}
	return failureMessage(code, providerCode)
}

var (
	payoutFields   = fieldSet("payoutId", "amount", "currency", "recipient", "clientReferenceId", "customerMessage", "metadata")
	payoutRequired = []string{"payoutId", "amount", "currency", "recipient"}
	refundFields   = fieldSet("refundId", "depositId", "amount", "currency", "clientReferenceId", "metadata")
	refundRequired = []string{"refundId", "depositId", "amount", "currency"}
)

func fieldSet(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

type refusal struct {
	status        int
	code, message string
}

func (r refusal) answer(id *ref) answer {
	return answer{ID: id, Status: "REJECTED", FailureReason: &failureReason{r.code, r.message}}
}

func badRequest(code, message string) *refusal { return &refusal{http.StatusBadRequest, code, message} }
func refused(code, message string) *refusal    { return &refusal{http.StatusOK, code, message} }
func invalidParam(name string) *refusal        { return badRequest("INVALID_PARAMETER", invalidMessage(name)) }
func missingParam(name string) *refusal        { return badRequest("MISSING_PARAMETER", missingMessage(name)) }

type outflowRequest struct {
	PayoutID          string           `json:"payoutId"`
	RefundID          string           `json:"refundId"`
	DepositID         string           `json:"depositId"`
	Amount            json.RawMessage  `json:"amount"`
	Currency          string           `json:"currency"`
	Recipient         *payer           `json:"recipient"`
	ClientReferenceID string           `json:"clientReferenceId"`
	CustomerMessage   *string          `json:"customerMessage"`
	Metadata          []map[string]any `json:"metadata"`
}

func (in outflowRequest) id(k kind) string {
	if k == refundKind {
		return in.RefundID
	}
	return in.PayoutID
}

// shape checks a payout or refund request the way deposits are checked: fields first, then their values.
func shape(raw []byte, k kind) (outflowRequest, *ref, *refusal) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return outflowRequest{}, nil, badRequest("INVALID_INPUT", messageBadJSON)
	}
	var in outflowRequest
	_ = json.Unmarshal(raw, &in)
	id := k.ref(in.id(k))
	if in.id(k) == "" {
		id = k.ref(newUUID())
	}
	allowed, required := payoutFields, payoutRequired
	if k == refundKind {
		allowed, required = refundFields, refundRequired
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if !allowed[name] {
			return in, id, badRequest("UNSUPPORTED_PARAMETER",
				"Request includes an unsupported parameter '"+name+"'. Please remove unsupported parameters from request body.")
		}
	}
	for _, name := range required {
		if v, ok := fields[name]; !ok || string(v) == "null" {
			return in, id, missingParam(name)
		}
	}
	if name := wrongType(fields); name != "" {
		return in, id, invalidParam(name)
	}
	_, amountOK := amountText(in.Amount)
	switch {
	case len(in.id(k)) != 36:
		return in, id, badRequest("INVALID_PARAMETER", k.label+" ID length must be equal to 36")
	case !amountOK:
		return in, id, invalidParam("amount")
	case !currencyPattern.MatchString(in.Currency):
		return in, id, invalidParam("currency")
	case len(in.Metadata) > 10:
		return in, id, badRequest("INVALID_PARAMETER", "Number of metadata items must not be more than 10")
	}
	if k == refundKind {
		if len(in.DepositID) != 36 {
			return in, id, badRequest("INVALID_PARAMETER", "Deposit ID length must be equal to 36")
		}
		return in, id, nil
	}
	switch {
	case in.Recipient == nil || in.Recipient.Type != "MMO":
		return in, id, invalidParam("type")
	case in.Recipient.AccountDetails.PhoneNumber == "":
		return in, id, missingParam("phoneNumber")
	case in.Recipient.AccountDetails.Provider == "":
		return in, id, missingParam("provider")
	case in.CustomerMessage != nil && utf8.RuneCountInString(*in.CustomerMessage) < 4:
		return in, id, badRequest("INVALID_PARAMETER", "Customer message length should not be less than 4")
	case in.CustomerMessage != nil && utf8.RuneCountInString(*in.CustomerMessage) > 22:
		return in, id, badRequest("INVALID_PARAMETER", "Customer message length should not be more than 22")
	case !providerPattern.MatchString(in.Recipient.AccountDetails.Provider):
		return in, id, invalidParam("provider")
	}
	return in, id, nil
}

func (s *Service) initiateOutflow(ctx context.Context, raw []byte, a Account, k kind) (int, answer, error) {
	in, id, problem := shape(raw, k)
	if problem != nil {
		return problem.status, problem.answer(id), nil
	}
	metadata, dup, err := flatMetadata(in.Metadata)
	if err != nil {
		return http.StatusBadRequest, invalidParam("metadata").answer(id), nil
	}
	if prior, err := s.store.payout(ctx, k, a.ID, id.id); err == nil {
		return http.StatusOK, answer{ID: id, Status: "DUPLICATE_IGNORED", Created: prior.CreatedAt.UTC().Format(timeLayout)}, nil
	} else if !errors.Is(err, ErrNotFound) {
		return 0, answer{}, err
	}
	amount, _ := amountText(in.Amount)
	p := payout{Kind: k, ID: id.id, AccountID: a.ID, Currency: currency, CustomerMessage: a.Name,
		ClientReferenceID: in.ClientReferenceID, Metadata: metadata, ProviderTxID: newUUID(), CreatedAt: s.books.Clock().Now()}
	var (
		prov provider
		d    deposit
	)
	if k == refundKind {
		d, prov, problem, err = s.refundable(ctx, a, in)
		p.DepositID, p.Phone, p.Provider = d.ID, d.Phone, d.Provider
	} else {
		p.Phone, p.Provider = in.Recipient.AccountDetails.PhoneNumber, in.Recipient.AccountDetails.Provider
		if in.CustomerMessage != nil {
			p.CustomerMessage = *in.CustomerMessage
		}
		var known bool
		if prov, known = providerByCode(p.Provider); known {
			problem = checkRecipient(in.Currency, p.Phone, prov)
		} else {
			problem = invalidPhone(p.Phone, p.Provider)
		}
	}
	if err != nil {
		return 0, answer{}, err
	}
	if problem == nil {
		var value int64
		value, problem = checkOutflowAmount(amount, prov)
		p.Amount = value
	}
	if problem == nil && dup != "" {
		problem = refused("DUPLICATE_METADATA_FIELD", "Duplicate field with fieldName '"+dup+"' in metadata. Fields must have unique names")
	}
	if problem == nil && k == refundKind {
		err := s.checkRefunds(ctx, s.store.db, p, d.Amount)
		if err != nil && !errors.As(err, &problem) {
			return 0, answer{}, err
		}
	}
	if problem == nil {
		available, err := s.available(ctx, s.store.db, a.ID)
		if err != nil {
			return 0, answer{}, err
		}
		// In hundredths pawaPay's 1% fee is the amount itself.
		if available < p.Amount*100+p.Amount {
			p.FailureCode = outOfFunds
		}
	}
	if problem != nil {
		return problem.status, problem.answer(id), nil
	}
	p, err = s.startOutflow(ctx, p, prov, a)
	var conflict *refusal
	switch {
	case errors.As(err, &conflict):
		return conflict.status, conflict.answer(id), nil
	case errors.Is(err, errDuplicate):
		created := p.CreatedAt
		if prior, err := s.store.payout(ctx, k, a.ID, id.id); err == nil {
			created = prior.CreatedAt
		}
		return http.StatusOK, answer{ID: id, Status: "DUPLICATE_IGNORED", Created: created.UTC().Format(timeLayout)}, nil
	case err != nil:
		return 0, answer{}, err
	}
	return http.StatusOK, answer{ID: id, Status: "ACCEPTED", Created: p.CreatedAt.UTC().Format(timeLayout)}, nil
}

func (r *refusal) Error() string { return r.code }

func invalidPhone(phone, providerCode string) *refusal {
	return refused("INVALID_PHONE_NUMBER", "The phone number '"+phone+"' seems to be invalid for the provider '"+providerCode+"'.")
}

func checkRecipient(cur, phone string, prov provider) *refusal {
	switch {
	case cur != currency:
		return refused("INVALID_CURRENCY", "The currency '"+cur+"' is not supported with provider '"+prov.code+
			"'. Please consult API docs for supported currencies.")
	case !digits.MatchString(phone):
		return refused("INVALID_PAYER_FORMAT", "Only numbers are accepted. No whitespaces, separators or prefixes like + or 0 are allowed")
	case !strings.HasPrefix(phone, "242"):
		return invalidPhone(phone, prov.code)
	case len(phone) < 12:
		return refused("INVALID_PAYER_FORMAT", "The MSISDN is too short for the identified country COG")
	case len(phone) > 12:
		return refused("INVALID_PAYER_FORMAT", "The MSISDN is too long for the identified country COG")
	}
	return nil
}

func checkOutflowAmount(amount string, prov provider) (int64, *refusal) {
	value, problem := checkAmount(amount, prov)
	switch {
	case problem != "":
		return 0, refused("INVALID_AMOUNT", problem)
	case value < prov.min || value > prov.max:
		return 0, refused("AMOUNT_OUT_OF_BOUNDS", fmt.Sprintf("The amount needs to be more than '%d' and less than '%d' for provider '%s'.",
			prov.min, prov.max, prov.code))
	}
	return value, nil
}

// refundable finds the deposit a refund is for, which must be COMPLETED and in the refund's currency.
func (s *Service) refundable(ctx context.Context, a Account, in outflowRequest) (deposit, provider, *refusal, error) {
	d, err := s.store.deposit(ctx, a.ID, in.DepositID)
	if errors.Is(err, ErrNotFound) {
		return d, provider{}, refused("DEPOSIT_NOT_FOUND", "No deposit found for requested id: "+in.DepositID), nil
	}
	if err != nil {
		return d, provider{}, nil, err
	}
	prov, _ := providerByCode(d.Provider)
	status, _, err := s.state(ctx, d)
	if err != nil {
		return d, prov, nil, err
	}
	switch {
	case status != "COMPLETED":
		return d, prov, refused("DEPOSIT_NOT_COMPLETED", "Requested deposit status must be COMPLETED"), nil
	case in.Currency != d.Currency:
		return d, prov, refused("INVALID_CURRENCY", "The currency '"+in.Currency+"' is not supported with provider '"+prov.code+
			"'. Please consult API docs for supported currencies."), nil
	}
	return d, prov, nil, nil
}

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// half is the part of an account's one pawaPay wallet the bank keeps at one operator.
type half struct {
	id, balance, held, fees int64
}

// half reads the wallet's part at the provider and the payouts and refunds still running from it:
// pawaPay sets their amount aside when it accepts them, and takes their fee when they complete (docs).
func (s *Service) half(ctx context.Context, q querier, prov provider, accountID string) (half, error) {
	var h half
	err := q.QueryRowContext(ctx, `SELECT a.id, a.balance, COALESCE(SUM(t.amount), 0), COALESCE(SUM(t.fee), 0)
		FROM accounts a LEFT JOIN transactions t ON t.merchant_id = a.id AND t.kind = 'payout' AND t.status = 'pending' AND t.expires_at > ?
		WHERE a.operator = ? AND a.kind = 'merchant' AND a.name = ? AND a.currency = ? GROUP BY a.id`,
		s.books.Clock().Now().UTC().Format(bank.TimeLayout), prov.operator, merchantName(accountID), currency).Scan(&h.id, &h.balance, &h.held, &h.fees)
	return h, err
}

// outflowFee is what pawaPay keeps of a completed payout or refund, on top of its amount: the sandbox
// took 2525 for 2500 paid out. Rounded down, as depositFee is.
func outflowFee(amount int64) int64 { return amount / 100 }

// available is what the account's wallet holds in hundredths of a franc, less what is set aside: one
// wallet for the country, as the sandbox has, whatever provider the money came in or goes out through.
// The bank books whole francs and rounds pawaPay's fees down; the hundredths it left out are taken
// here, so the wallet holds what the sandbox's does (a 4% fee on 105 is 4.20).
func (s *Service) available(ctx context.Context, q querier, accountID string) (int64, error) {
	var n int64
	for _, p := range providers {
		h, err := s.half(ctx, q, p, accountID)
		if err != nil {
			return 0, err
		}
		n += h.balance - h.held
	}
	var cut int64
	err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(CASE t.kind WHEN 'collection' THEN t.amount * 4 % 100 ELSE t.amount % 100 END), 0)
		FROM transactions t JOIN accounts a ON a.id = t.merchant_id
		WHERE a.kind = 'merchant' AND a.name = ? AND a.currency = ? AND t.status = 'successful'`,
		merchantName(accountID), currency).Scan(&cut)
	return n*100 - cut, err
}

// francs writes hundredths of a franc as the sandbox writes a balance: "14170.5", "14019".
func francs(hundredths int64) string {
	sign := ""
	if hundredths < 0 {
		sign, hundredths = "-", -hundredths
	}
	s := sign + strconv.FormatInt(hundredths/100, 10)
	if c := hundredths % 100; c != 0 {
		s += strings.TrimRight(fmt.Sprintf(".%02d", c), "0")
	}
	return s
}

// cover moves money to the provider's half of the wallet from the other's when the payouts running
// there need more than it holds with their fees, so the bank can pay them out at that operator. It
// takes nothing the other half's own running payouts need: a wallet short of a fee fails out of funds.
func (s *Service) cover(ctx context.Context, tx *sql.Tx, prov provider, accountID string) error {
	here, err := s.half(ctx, tx, prov, accountID)
	need := here.held + here.fees
	if err != nil || here.balance >= need {
		return err
	}
	for _, p := range providers {
		if p.code == prov.code {
			continue
		}
		there, err := s.half(ctx, tx, p, accountID)
		if err != nil {
			return err
		}
		if move := min(need-here.balance, there.balance-there.held-there.fees); move > 0 {
			return s.books.Transfer(ctx, tx, there.id, here.id, move)
		}
		return nil
	}
	return nil
}

// checkRefunds runs again in the refund's own database transaction, so two refunds of one deposit
// can't both pass: only one may run at a time, and together they may not exceed the deposit.
func (s *Service) checkRefunds(ctx context.Context, q querier, p payout, deposited int64) error {
	rows, err := q.QueryContext(ctx, `SELECT p.amount, COALESCE(t.status, ''), COALESCE(t.expires_at, ''), p.reconciling_until
		FROM pawapay_payouts p LEFT JOIN transactions t ON t.id = p.transaction_id
		WHERE p.account_id = ? AND p.kind = 'refund' AND p.deposit_id = ? AND p.payout_id <> ?`, p.AccountID, p.DepositID, p.ID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	now := s.books.Clock().Now().UTC().Format(bank.TimeLayout)
	var refunded int64
	running := false
	for rows.Next() {
		var (
			amount                      int64
			status, expires, reconciles string
		)
		if err := rows.Scan(&amount, &status, &expires, &reconciles); err != nil {
			return err
		}
		switch {
		case status == string(bank.Pending) && expires > now, status == string(bank.Successful) && reconciles > now:
			running = true
			refunded += amount
		case status == string(bank.Successful):
			refunded += amount
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	switch {
	case running:
		return refused("REFUND_IN_PROGRESS", "Another refund of deposit with ID "+p.DepositID+" is still being processed.")
	case refunded >= deposited:
		return refused("INVALID_STATE", "Requested deposit has been already refunded")
	case refunded+p.Amount > deposited:
		return refused("INVALID_AMOUNT", fmt.Sprintf("The requested refund amount '%d' is more than the refundable part of the original deposit '%d'",
			p.Amount, deposited-refunded))
	}
	return nil
}

const outOfFunds = "PAWAPAY_WALLET_OUT_OF_FUNDS"

var errOutOfFunds = errors.New("pawapay: wallet out of funds")

// failAtOnce records a payout or refund that fails without moving money and calls back, as the
// sandbox does with one its wallet can't pay: it is ACCEPTED, then FAILED.
func (s *Service) failAtOnce(ctx context.Context, p payout, code string) (payout, error) {
	p.TransactionID, p.FailureCode = sql.NullString{}, code
	p.ReconcilingUntil, p.Enqueued = "", false
	if err := insertPayout(ctx, s.store.db, p); err != nil {
		return p, err
	}
	s.announce(s.payoutNotice(p))
	return p, nil
}

// startOutflow records the payout or refund with its bank transaction and runs it at once: nobody
// approves a payout. A stuck rule leaves it ENQUEUED, an ambiguous one IN_RECONCILIATION for a while.
func (s *Service) startOutflow(ctx context.Context, p payout, prov provider, a Account) (payout, error) {
	if p.FailureCode != "" {
		return s.failAtOnce(ctx, p, p.FailureCode)
	}
	wallet := walletName(prov, p.Phone)
	outcome, test := "", false
	if p.Kind == payoutKind {
		outcome, test = payoutOutcome(p.Phone)
	}
	window := approvalWindow
	if rule, ok := faults.FromContext(ctx); ok {
		switch rule.Fault {
		case faults.Stuck:
			window, p.Enqueued = forever, true
		case faults.Ambiguous:
			delay := rule.Delay
			if delay == 0 {
				delay = reconcilingFor
			}
			p.ReconcilingUntil = s.books.Clock().Now().Add(delay).UTC().Format(bank.TimeLayout)
		}
	}
	if test {
		if _, err := s.books.OpenCustomer(ctx, prov.operator, wallet, currency, 0); err != nil && !errors.Is(err, bank.ErrExists) {
			return p, err
		}
		if outcome == "IN_RECONCILIATION" {
			window, p.ReconcilingUntil = forever, reconcilingForever
		}
	} else if err := s.books.EnsureCustomer(ctx, prov.operator, wallet, currency); err != nil {
		return p, err
	}
	var deposited int64
	if p.Kind == refundKind {
		d, err := s.store.deposit(ctx, a.ID, p.DepositID)
		if err != nil {
			return p, err
		}
		deposited = d.Amount
	}
	t, err := s.books.RequestWith(ctx, bank.Request{Kind: bank.Payout, Operator: prov.operator, Merchant: merchantName(a.ID),
		Phone: wallet, Amount: p.Amount, Currency: currency, PartnerRef: p.Kind.name + ":" + p.ID, ExternalID: p.ClientReferenceID,
		Window: window, Fee: outflowFee(p.Amount)}, func(tx *sql.Tx, t bank.Transaction) error {
		// Checked again here, with this payout already set aside, so two at once can't both pass.
		left, err := s.available(ctx, tx, a.ID)
		if err != nil {
			return err
		}
		if left < p.Amount {
			return errOutOfFunds
		}
		if err := s.cover(ctx, tx, prov, a.ID); err != nil {
			return err
		}
		if p.Kind == refundKind {
			if err := s.checkRefunds(ctx, tx, p, deposited); err != nil {
				return err
			}
		}
		p.TransactionID = sql.NullString{String: t.ID, Valid: true}
		return insertPayout(ctx, tx, p)
	})
	switch {
	case errors.Is(err, bank.ErrNoCustomer), errors.Is(err, bank.ErrCurrency):
		return s.failAtOnce(ctx, p, "RECIPIENT_NOT_FOUND")
	case errors.Is(err, errOutOfFunds):
		return s.failAtOnce(ctx, p, outOfFunds)
	case errors.Is(err, bank.ErrDuplicate):
		return p, errDuplicate
	case err != nil:
		return p, err
	}
	switch {
	case p.Enqueued, test && outcome == "IN_RECONCILIATION":
		return p, nil
	case test && outcome != "COMPLETED":
		_, err = s.books.RefuseWith(ctx, t.ID, bank.ReasonRefused, func(tx *sql.Tx) error {
			return setPayoutFailure(ctx, tx, p, outcome)
		})
		if err == nil {
			p.FailureCode = outcome
		}
	default:
		_, err = s.books.Approve(ctx, t.ID)
	}
	if err != nil {
		// The payout is booked: answer ACCEPTED and leave it PROCESSING, as a glitch at the provider would.
		s.logger.Error("pawapay payout", "id", p.ID, "err", err)
		return p, nil
	}
	s.announce(s.payoutNotice(p))
	return p, nil
}

func (s *Service) payoutState(ctx context.Context, p payout) (string, string, error) {
	now := s.books.Clock().Now().UTC().Format(bank.TimeLayout)
	if p.ReconcilingUntil != "" && now < p.ReconcilingUntil {
		return "IN_RECONCILIATION", "", nil
	}
	if !p.TransactionID.Valid {
		return "FAILED", p.FailureCode, nil
	}
	t, err := s.books.Transaction(ctx, p.TransactionID.String)
	if err != nil {
		return "", "", err
	}
	switch t.Status {
	case bank.Successful:
		return "COMPLETED", "", nil
	case bank.Pending:
		switch {
		case p.Enqueued:
			return "ENQUEUED", "", nil
		case p.ReconcilingUntil != "":
			// As with deposits: once IN_RECONCILIATION, a payout stays there until it is final.
			return "IN_RECONCILIATION", "", nil
		}
		return "PROCESSING", "", nil
	}
	switch {
	case p.FailureCode != "":
		return "FAILED", p.FailureCode, nil
	case t.Reason == bank.ReasonNotEnoughFunds:
		return "FAILED", outOfFunds, nil
	}
	return "FAILED", "UNSPECIFIED_FAILURE", nil
}

type payoutData struct {
	PayoutID              string          `json:"payoutId,omitempty"`
	RefundID              string          `json:"refundId,omitempty"`
	Status                string          `json:"status"`
	Amount                string          `json:"amount"`
	Currency              string          `json:"currency"`
	Country               string          `json:"country"`
	Recipient             payer           `json:"recipient"`
	CustomerMessage       string          `json:"customerMessage"`
	ClientReferenceID     string          `json:"clientReferenceId,omitempty"`
	Created               string          `json:"created"`
	ProviderTransactionID string          `json:"providerTransactionId,omitempty"`
	FailureReason         *failureReason  `json:"failureReason,omitempty"`
	Metadata              json.RawMessage `json:"metadata,omitempty"`
}

func (s *Service) payoutData(ctx context.Context, p payout) (payoutData, error) {
	status, code, err := s.payoutState(ctx, p)
	if err != nil {
		return payoutData{}, err
	}
	out := payoutData{Status: status, Amount: strconv.FormatInt(p.Amount, 10) + ".00", Currency: p.Currency, Country: country,
		Recipient:       payer{Type: "MMO", AccountDetails: accountDetails{PhoneNumber: p.Phone, Provider: p.Provider}},
		CustomerMessage: p.CustomerMessage, ClientReferenceID: p.ClientReferenceID, Created: p.CreatedAt.UTC().Format(timeLayout)}
	if p.Kind == refundKind {
		out.RefundID = p.ID
	} else {
		out.PayoutID = p.ID
	}
	if p.Metadata != "" {
		out.Metadata = json.RawMessage(p.Metadata)
	}
	switch status {
	case "COMPLETED":
		out.ProviderTransactionID = p.ProviderTxID
	case "FAILED":
		out.FailureReason = &failureReason{code, payoutFailureMessage(code, p.Provider)}
	}
	return out, nil
}

func (s *Service) payoutNotice(p payout) notice {
	return notice{kind: p.Kind, accountID: p.AccountID, id: p.ID, phone: p.Phone, reconcilingUntil: p.ReconcilingUntil,
		data: func(ctx context.Context) (string, any, error) {
			data, err := s.payoutData(ctx, p)
			return data.Status, data, err
		},
		markNotified: func(ctx context.Context) (bool, error) { return s.store.markPayoutNotified(ctx, p) }}
}

func (s *Service) initiateHandler(k kind) func(http.ResponseWriter, *http.Request, Account) {
	return func(w http.ResponseWriter, r *http.Request, a Account) {
		raw, err := readBody(w, r)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, badRequest("INVALID_INPUT", messageBadJSON).answer(nil))
			return
		}
		status, out, err := s.initiateOutflow(r.Context(), raw, a, k)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		writeJSON(w, status, out)
	}
}

// bulk runs each payout of the list as POST /v2/payouts would and answers with one result each,
// in the order given, however many there are; a request that is not a list is refused whole and an
// empty list gets the sandbox's 500.
func (s *Service) bulk(w http.ResponseWriter, r *http.Request, a Account) {
	raw, err := readBody(w, r)
	var items []json.RawMessage
	if err != nil || json.Unmarshal(raw, &items) != nil || items == nil {
		writeJSON(w, http.StatusBadRequest, badRequest("INVALID_INPUT", messageBadJSON).answer(payoutKind.ref(newUUID())))
		return
	}
	if len(items) == 0 {
		writeJSON(w, http.StatusInternalServerError, answer{FailureReason: &failureReason{"UNKNOWN_ERROR", messageUnknown}})
		return
	}
	out := make([]answer, 0, len(items))
	for _, item := range items {
		_, one, err := s.initiateOutflow(r.Context(), item, a, payoutKind)
		if err != nil {
			// The others may have moved money already: this one alone answers as pawaPay's 500 does.
			s.logger.Error("pawapay bulk payout", "err", err)
			var in struct {
				PayoutID string `json:"payoutId"`
			}
			_ = json.Unmarshal(item, &in)
			one = answer{ID: payoutKind.ref(in.PayoutID), FailureReason: &failureReason{"UNKNOWN_ERROR", messageUnknown}}
		}
		out = append(out, one)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Service) payoutStatus(k kind) func(http.ResponseWriter, *http.Request, Account) {
	return func(w http.ResponseWriter, r *http.Request, a Account) {
		p, err := s.store.payout(r.Context(), k, a.ID, r.PathValue("id"))
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusOK, map[string]string{"status": "NOT_FOUND"})
			return
		}
		if err != nil {
			s.internal(w, r, err)
			return
		}
		data, err := s.payoutData(r.Context(), p)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, struct {
			Data   payoutData `json:"data"`
			Status string     `json:"status"`
		}{data, "FOUND"})
	}
}

// findOutflow answers NOT_FOUND itself and returns false when there is no such payout or refund.
func (s *Service) findOutflow(w http.ResponseWriter, r *http.Request, a Account, k kind) (payout, string, bool) {
	id := r.PathValue("id")
	p, err := s.store.payout(r.Context(), k, a.ID, id)
	if errors.Is(err, ErrNotFound) {
		writeJSON(w, http.StatusOK, refused("NOT_FOUND", "Payment with this ID was not found.").answer(k.ref(id)))
		return p, "", false
	}
	if err != nil {
		s.internal(w, r, err)
		return p, "", false
	}
	status, _, err := s.payoutState(r.Context(), p)
	if err != nil {
		s.internal(w, r, err)
		return p, "", false
	}
	return p, status, true
}

func (s *Service) payoutResend(k kind) func(http.ResponseWriter, *http.Request, Account) {
	return func(w http.ResponseWriter, r *http.Request, a Account) {
		p, status, ok := s.findOutflow(w, r, a, k)
		if !ok {
			return
		}
		if status != "COMPLETED" && status != "FAILED" {
			writeJSON(w, http.StatusOK, refused("INVALID_STATE", "Cannot resend callback as the payment is not in a final state.").answer(k.ref(p.ID)))
			return
		}
		s.sends.Go(func() { s.deliver(s.payoutNotice(p), 1, "", true) })
		writeJSON(w, http.StatusOK, answer{ID: k.ref(p.ID), Status: "ACCEPTED"})
	}
}

// failEnqueued cancels a payout or refund still ENQUEUED: it fails MANUALLY_CANCELLED and calls back.
func (s *Service) failEnqueued(k kind) func(http.ResponseWriter, *http.Request, Account) {
	notEnqueued := k.label + " is not enqueued. Only enqueued " + k.plural + " can be cancelled."
	return func(w http.ResponseWriter, r *http.Request, a Account) {
		p, status, ok := s.findOutflow(w, r, a, k)
		if !ok {
			return
		}
		if status != "ENQUEUED" {
			writeJSON(w, http.StatusOK, refused("INVALID_STATE", notEnqueued).answer(k.ref(p.ID)))
			return
		}
		_, err := s.books.RefuseWith(r.Context(), p.TransactionID.String, bank.ReasonRefused, func(tx *sql.Tx) error {
			return setPayoutFailure(r.Context(), tx, p, "MANUALLY_CANCELLED")
		})
		p.FailureCode = "MANUALLY_CANCELLED"
		if errors.Is(err, bank.ErrDecided) {
			writeJSON(w, http.StatusOK, refused("INVALID_STATE", notEnqueued).answer(k.ref(p.ID)))
			return
		}
		if err != nil {
			s.internal(w, r, err)
			return
		}
		s.announce(s.payoutNotice(p))
		writeJSON(w, http.StatusOK, answer{ID: k.ref(p.ID), Status: "ACCEPTED"})
	}
}

func (s *Service) Fund(ctx context.Context, accountID, providerCode string, amount int64) (bank.Account, error) {
	prov, ok := providerByCode(providerCode)
	if !ok {
		return bank.Account{}, ErrNoProvider
	}
	if _, err := s.store.account(ctx, accountID); err != nil {
		return bank.Account{}, err
	}
	w, err := s.books.FindAccount(ctx, prov.operator, bank.MerchantAccount, merchantName(accountID), currency)
	if err != nil {
		return bank.Account{}, err
	}
	return s.books.Fund(ctx, w.ID, amount)
}

var ErrNoProvider = errors.New("pawapay: provider must be MTN_MOMO_COG or AIRTEL_COG")
