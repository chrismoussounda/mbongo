package pawapay

import (
	"bytes"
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

const timeLayout = "2006-01-02T15:04:05Z"

var (
	amountSyntax    = regexp.MustCompile(`^-?[0-9]*[.]?[0-9]+$`)
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
	digits          = regexp.MustCompile(`^[0-9]+$`)
	preAuthPattern  = regexp.MustCompile(`^[a-zA-Z0-9]{1,36}$`)
)

// The sandbox's test numbers end a deposit at once, the same way every time.
var sandboxOutcomes = map[string]string{
	"029": "PAYER_NOT_FOUND", "039": "PAYMENT_NOT_APPROVED", "049": "INSUFFICIENT_BALANCE",
	"069": "UNSPECIFIED_FAILURE", "129": "IN_RECONCILIATION", "789": "COMPLETED",
}

func sandboxOutcome(phone string) (string, bool) {
	if !strings.HasPrefix(phone, "242063456") && !strings.HasPrefix(phone, "242053456") || len(phone) != 12 {
		return "", false
	}
	o, ok := sandboxOutcomes[phone[9:]]
	return o, ok
}

var failureMessages = map[string]string{
	"PAYER_NOT_FOUND":      "The customer does not have an account with the provider.",
	"PAYMENT_NOT_APPROVED": "The customer did not approve the payment. Either the customer did not enter their PIN in time or incorrect PIN was entered.",
	"INSUFFICIENT_BALANCE": "The customer does not have enough funds to complete the payment.",
}

func failureMessage(code, providerCode string) string {
	if m, ok := failureMessages[code]; ok {
		return m
	}
	return "The provider '" + providerCode + "' did not specify a reason for this failure."
}

type accountDetails struct {
	PhoneNumber string `json:"phoneNumber"`
	Provider    string `json:"provider"`
}

type payer struct {
	Type           string         `json:"type"`
	AccountDetails accountDetails `json:"accountDetails"`
}

var (
	depositFields = map[string]bool{"depositId": true, "amount": true, "currency": true, "payer": true,
		"preAuthorisationCode": true, "clientReferenceId": true, "customerMessage": true, "metadata": true}
	required = []string{"depositId", "amount", "currency", "payer"}
)

// optionalTypes holds a value of the type each optional field must have; null counts as left out.
var optionalTypes = map[string]func() any{
	"preAuthorisationCode": func() any { return new(string) },
	"clientReferenceId":    func() any { return new(string) },
	"customerMessage":      func() any { return new(string) },
	"metadata":             func() any { return new([]map[string]any) },
}

// wrongType names the first optional field whose JSON type is wrong, so it is refused rather than
// dropped.
func wrongType(fields map[string]json.RawMessage) string {
	for _, name := range slices.Sorted(maps.Keys(optionalTypes)) {
		if v, ok := fields[name]; ok && json.Unmarshal(v, optionalTypes[name]()) != nil {
			return name
		}
	}
	return ""
}

// initiate checks a deposit in the order the sandbox does, then records it and asks the payer.
func (s *Service) initiate(w http.ResponseWriter, r *http.Request, a Account) {
	raw, err := readBody(w, r)
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &fields) != nil {
		writeJSON(w, http.StatusBadRequest, answer{Status: "REJECTED", FailureReason: &failureReason{"INVALID_INPUT", messageBadJSON}})
		return
	}
	var in struct {
		DepositID            string           `json:"depositId"`
		Amount               json.RawMessage  `json:"amount"`
		Currency             string           `json:"currency"`
		Payer                *payer           `json:"payer"`
		PreAuthorisationCode *string          `json:"preAuthorisationCode"`
		ClientReferenceID    string           `json:"clientReferenceId"`
		CustomerMessage      *string          `json:"customerMessage"`
		Metadata             []map[string]any `json:"metadata"`
	}
	_ = json.Unmarshal(raw, &in)
	id := idOf(in.DepositID)
	if in.DepositID == "" {
		id = idOf(newUUID())
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if !depositFields[name] {
			reject(w, http.StatusBadRequest, id, "UNSUPPORTED_PARAMETER",
				"Request includes an unsupported parameter '"+name+"'. Please remove unsupported parameters from request body.")
			return
		}
	}
	for _, name := range required {
		if v, ok := fields[name]; !ok || string(v) == "null" {
			missing(w, id, name)
			return
		}
	}
	if name := wrongType(fields); name != "" {
		invalid(w, id, name)
		return
	}
	amount, ok := amountText(in.Amount)
	switch {
	case len(in.DepositID) != 36:
		reject(w, http.StatusBadRequest, id, "INVALID_PARAMETER", "Deposit ID length must be equal to 36")
		return
	case !ok:
		invalid(w, id, "amount")
		return
	case !currencyPattern.MatchString(in.Currency):
		invalid(w, id, "currency")
		return
	case in.Payer == nil || in.Payer.Type != "MMO":
		invalid(w, id, "type")
		return
	case in.Payer.AccountDetails.PhoneNumber == "":
		missing(w, id, "phoneNumber")
		return
	case in.Payer.AccountDetails.Provider == "":
		missing(w, id, "provider")
		return
	case in.PreAuthorisationCode != nil && !preAuthPattern.MatchString(*in.PreAuthorisationCode):
		invalid(w, id, "preAuthorisationCode")
		return
	case in.CustomerMessage != nil && utf8.RuneCountInString(*in.CustomerMessage) < 4:
		reject(w, http.StatusBadRequest, id, "INVALID_PARAMETER", "Customer message length should not be less than 4")
		return
	case in.CustomerMessage != nil && utf8.RuneCountInString(*in.CustomerMessage) > 22:
		reject(w, http.StatusBadRequest, id, "INVALID_PARAMETER", "Customer message length should not be more than 22")
		return
	case len(in.Metadata) > 10:
		reject(w, http.StatusBadRequest, id, "INVALID_PARAMETER", "Number of metadata items must not be more than 10")
		return
	}
	prov, known := providerByCode(in.Payer.AccountDetails.Provider)
	if !known {
		invalid(w, id, "provider")
		return
	}
	metadata, dup, err := flatMetadata(in.Metadata)
	if err != nil {
		invalid(w, id, "metadata")
		return
	}

	if prior, err := s.store.deposit(r.Context(), a.ID, in.DepositID); err == nil {
		writeJSON(w, http.StatusOK, answer{ID: id, Status: "DUPLICATE_IGNORED", Created: prior.CreatedAt.UTC().Format(timeLayout)})
		return
	} else if !errors.Is(err, ErrNotFound) {
		s.internal(w, r, err)
		return
	}

	phone := in.Payer.AccountDetails.PhoneNumber
	value, problem := checkAmount(amount, prov)
	switch {
	case problem != "":
		reject(w, http.StatusOK, id, "INVALID_AMOUNT", problem)
		return
	case in.Currency != currency:
		reject(w, http.StatusOK, id, "INVALID_CURRENCY", "The currency '"+in.Currency+"' is not supported with provider '"+
			prov.code+"'. Please consult API docs for supported currencies.")
		return
	case !digits.MatchString(phone):
		reject(w, http.StatusOK, id, "INVALID_PAYER_FORMAT",
			"Only numbers are accepted. No whitespaces, separators or prefixes like + or 0 are allowed")
		return
	case !strings.HasPrefix(phone, "242"):
		reject(w, http.StatusOK, id, "INVALID_PHONE_NUMBER", "The phone number '"+phone+"' seems to be invalid for the provider '"+prov.code+"'.")
		return
	case len(phone) < 12:
		reject(w, http.StatusOK, id, "INVALID_PAYER_FORMAT", "The MSISDN is too short for the identified country COG")
		return
	case len(phone) > 12:
		reject(w, http.StatusOK, id, "INVALID_PAYER_FORMAT", "The MSISDN is too long for the identified country COG")
		return
	case value < prov.min || value > prov.max:
		reject(w, http.StatusOK, id, "AMOUNT_OUT_OF_BOUNDS", fmt.Sprintf("The amount needs to be more than '%d' and less than '%d' for provider '%s'.",
			prov.min, prov.max, prov.code))
		return
	case dup != "":
		reject(w, http.StatusOK, id, "DUPLICATE_METADATA_FIELD", "Duplicate field with fieldName '"+dup+"' in metadata. Fields must have unique names")
		return
	}

	message := a.Name
	if in.CustomerMessage != nil {
		message = *in.CustomerMessage
	}
	d := deposit{ID: in.DepositID, AccountID: a.ID, Provider: prov.code, Phone: phone, Amount: value, Currency: currency,
		CustomerMessage: message, ClientReferenceID: in.ClientReferenceID, Metadata: metadata, ProviderTxID: newUUID(),
		CreatedAt: s.books.Clock().Now()}
	d, err = s.start(r.Context(), d, prov, a)
	if errors.Is(err, errDuplicate) {
		if prior, err := s.store.deposit(r.Context(), a.ID, in.DepositID); err == nil {
			d.CreatedAt = prior.CreatedAt
		}
		writeJSON(w, http.StatusOK, answer{ID: id, Status: "DUPLICATE_IGNORED", Created: d.CreatedAt.UTC().Format(timeLayout)})
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, answer{ID: id, Status: "ACCEPTED", Created: d.CreatedAt.UTC().Format(timeLayout),
		NextStep: "FINAL_STATUS"})
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	var b bytes.Buffer
	_, err := b.ReadFrom(http.MaxBytesReader(w, r.Body, maxBody))
	return b.Bytes(), err
}

// amountText takes the amount as a JSON string or number, as the sandbox does. Only a decimal it
// cannot read is a bad parameter ("100.", "1e2", "+5"); the rest is refused by checkAmount.
func amountText(raw json.RawMessage) (string, bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, len(s) <= 23 && amountSyntax.MatchString(s)
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String(), amountSyntax.MatchString(n.String())
	}
	return "", false
}

// checkAmount gives the sandbox's message for an amount it refuses, in the sandbox's order, or the
// amount in whole francs.
func checkAmount(s string, prov provider) (int64, string) {
	whole, decimals, _ := strings.Cut(s, ".")
	zero := strings.Trim(whole+decimals, "0") == ""
	switch {
	case strings.HasPrefix(s, "-"):
		return 0, "Amount should be greater than 0!"
	case len(whole) > 1 && whole[0] == '0':
		return 0, "Leading zeroes not allowed!"
	case len(whole) > 18:
		return 0, "Amount must be less than 1000000000000000000!"
	case zero:
		return 0, "Amount should be greater than 0!"
	case decimals != "":
		return 0, "The provider '" + prov.code + "' only supports up to '0' decimal places in amount."
	}
	v, _ := strconv.ParseInt(whole, 10, 64)
	return v, ""
}

// flatMetadata turns pawaPay's list of one-key items into the flat object it answers with, dropping
// isPII; dup names a key given twice.
func flatMetadata(items []map[string]any) (string, string, error) {
	if len(items) == 0 {
		return "", "", nil
	}
	flat := map[string]string{}
	var keys []string
	for _, item := range items {
		// A JSON object has no order once decoded: keys of one item are sorted, items keep theirs.
		for _, k := range slices.Sorted(maps.Keys(item)) {
			v := item[k]
			if k == "isPII" {
				continue
			}
			str, ok := v.(string)
			if !ok {
				return "", "", errors.New("metadata value is not a string")
			}
			if _, seen := flat[k]; seen {
				return "", k, nil
			}
			flat[k] = str
			keys = append(keys, k)
		}
	}
	// Kept in the order given, as pawaPay gives them back.
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kj, _ := json.Marshal(k)
		vj, _ := json.Marshal(flat[k])
		b.Write(kj)
		b.WriteByte(':')
		b.Write(vj)
	}
	b.WriteByte('}')
	return b.String(), "", nil
}

// depositFee is what pawaPay keeps of a deposit: the sandbox credited 960 of 1000. Mbongo's bank has
// no decimals, so it is rounded down there; available takes the hundredths left.
func depositFee(amount int64) int64 { return amount * 4 / 100 }

// walletName is the payer's wallet as Mbongo's MTN and Airtel keep it: MTN with 242, Airtel without.
func walletName(prov provider, phone string) string {
	if prov.operator == bank.Airtel {
		return strings.TrimPrefix(phone, "242")
	}
	return phone
}

// start records the deposit with its bank transaction. A sandbox test number settles at once; a
// number with no wallet fails PAYER_NOT_FOUND; any other waits for the payer's phone.
func (s *Service) start(ctx context.Context, d deposit, prov provider, a Account) (deposit, error) {
	wallet := walletName(prov, d.Phone)
	outcome, test := sandboxOutcome(d.Phone)
	window := approvalWindow
	if rule, ok := faults.FromContext(ctx); ok {
		switch rule.Fault {
		case faults.Stuck:
			window = forever
		case faults.Ambiguous:
			delay := rule.Delay
			if delay == 0 {
				delay = reconcilingFor
			}
			d.ReconcilingUntil = s.books.Clock().Now().Add(delay).UTC().Format(bank.TimeLayout)
		}
	}
	if test {
		if err := s.testWallet(ctx, prov.operator, wallet, d.Amount); err != nil {
			return d, err
		}
		if outcome == "IN_RECONCILIATION" {
			window = forever
			d.ReconcilingUntil = reconcilingForever
		}
	} else if err := s.books.EnsureCustomer(ctx, prov.operator, wallet, currency); err != nil {
		return d, err
	}
	t, err := s.books.RequestWith(ctx, bank.Request{Kind: bank.Collection, Operator: prov.operator, Merchant: merchantName(a.ID),
		Phone: wallet, Amount: d.Amount, Currency: currency, PartnerRef: d.ID, ExternalID: d.ClientReferenceID, Window: window,
		Fee: depositFee(d.Amount)},
		func(tx *sql.Tx, t bank.Transaction) error {
			d.TransactionID = sql.NullString{String: t.ID, Valid: true}
			return insertDeposit(ctx, tx, d)
		})
	if errors.Is(err, bank.ErrNoCustomer) || errors.Is(err, bank.ErrCurrency) {
		d.TransactionID, d.FailureCode = sql.NullString{}, "PAYER_NOT_FOUND"
		if err := insertDeposit(ctx, s.store.db, d); err != nil {
			return d, err
		}
		s.notify(d)
		return d, nil
	}
	if errors.Is(err, bank.ErrDuplicate) {
		return d, errDuplicate
	}
	if err != nil {
		return d, err
	}
	switch {
	case test && outcome == "IN_RECONCILIATION", faults.Is(ctx, faults.Stuck):
		// A stuck rule wins over a test number's outcome: the deposit never runs by itself.
		return d, nil
	case test && outcome == "COMPLETED":
		_, err = s.books.Approve(ctx, t.ID)
	case test && outcome != "IN_RECONCILIATION":
		if _, err = s.store.db.ExecContext(ctx, "UPDATE pawapay_deposits SET failure_code = ? WHERE account_id = ? AND deposit_id = ?",
			outcome, d.AccountID, d.ID); err == nil {
			d.FailureCode = outcome
			reason := bank.ReasonRefused
			if outcome == "INSUFFICIENT_BALANCE" {
				reason = bank.ReasonNotEnoughFunds
			}
			_, err = s.books.Refuse(ctx, t.ID, reason)
		}
	case a.AutoApprove || s.autoApprove:
		_, err = s.books.Approve(ctx, t.ID)
	default:
		return d, nil
	}
	if err != nil {
		// The deposit is booked: answer ACCEPTED as MTN and Airtel do, and let it wait for the payer.
		s.logger.Error("pawapay start", "deposit", d.ID, "err", err)
		return d, nil
	}
	s.notify(d)
	return d, nil
}

// state is the deposit's status as pawaPay reports it, and the failure code when FAILED.
func (s *Service) state(ctx context.Context, d deposit) (string, string, error) {
	now := s.books.Clock().Now().UTC().Format(bank.TimeLayout)
	if d.ReconcilingUntil != "" && now < d.ReconcilingUntil {
		return "IN_RECONCILIATION", "", nil
	}
	if !d.TransactionID.Valid {
		return "FAILED", d.FailureCode, nil
	}
	t, err := s.books.Transaction(ctx, d.TransactionID.String)
	if err != nil {
		return "", "", err
	}
	switch t.Status {
	case bank.Successful:
		return "COMPLETED", "", nil
	case bank.Pending:
		// A deposit once IN_RECONCILIATION never goes back to PROCESSING: it stays there until it is final.
		if d.ReconcilingUntil != "" {
			return "IN_RECONCILIATION", "", nil
		}
		return "PROCESSING", "", nil
	}
	switch {
	case d.FailureCode != "":
		return "FAILED", d.FailureCode, nil
	case t.Reason == bank.ReasonNotEnoughFunds:
		return "FAILED", "INSUFFICIENT_BALANCE", nil
	}
	// A refusal and a prompt left unanswered both read as the payer not entering their PIN.
	return "FAILED", "PAYMENT_NOT_APPROVED", nil
}

type depositData struct {
	DepositID             string          `json:"depositId"`
	Status                string          `json:"status"`
	Amount                string          `json:"amount"`
	Currency              string          `json:"currency"`
	Country               string          `json:"country"`
	Payer                 payer           `json:"payer"`
	CustomerMessage       string          `json:"customerMessage"`
	ClientReferenceID     string          `json:"clientReferenceId,omitempty"`
	Created               string          `json:"created"`
	ProviderTransactionID string          `json:"providerTransactionId,omitempty"`
	FailureReason         *failureReason  `json:"failureReason,omitempty"`
	Metadata              json.RawMessage `json:"metadata,omitempty"`
}

// data is the deposit as the status call and the callback give it; amounts carry two decimals, as
// the sandbox writes them even for XAF.
func (s *Service) data(ctx context.Context, d deposit) (depositData, error) {
	status, code, err := s.state(ctx, d)
	if err != nil {
		return depositData{}, err
	}
	out := depositData{DepositID: d.ID, Status: status, Amount: strconv.FormatInt(d.Amount, 10) + ".00", Currency: d.Currency,
		Country: country, Payer: payer{Type: "MMO", AccountDetails: accountDetails{PhoneNumber: d.Phone, Provider: d.Provider}},
		CustomerMessage: d.CustomerMessage, ClientReferenceID: d.ClientReferenceID, Created: d.CreatedAt.UTC().Format(timeLayout)}
	if d.Metadata != "" {
		out.Metadata = json.RawMessage(d.Metadata)
	}
	switch status {
	case "COMPLETED":
		out.ProviderTransactionID = d.ProviderTxID
	case "FAILED":
		out.FailureReason = &failureReason{code, failureMessage(code, d.Provider)}
	}
	return out, nil
}

func (s *Service) status(w http.ResponseWriter, r *http.Request, a Account) {
	d, err := s.store.deposit(r.Context(), a.ID, r.PathValue("id"))
	if errors.Is(err, ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "NOT_FOUND"})
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	data, err := s.data(r.Context(), d)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Data   depositData `json:"data"`
		Status string      `json:"status"`
	}{data, "FOUND"})
}

// resend sends the callback of a final deposit again, whether or not it went out before.
func (s *Service) resend(w http.ResponseWriter, r *http.Request, a Account) {
	id := r.PathValue("id")
	d, err := s.store.deposit(r.Context(), a.ID, id)
	if errors.Is(err, ErrNotFound) {
		reject(w, http.StatusOK, idOf(id), "NOT_FOUND", "Payment with this ID was not found.")
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	status, _, err := s.state(r.Context(), d)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if status != "COMPLETED" && status != "FAILED" {
		reject(w, http.StatusOK, idOf(id), "INVALID_STATE", "Cannot resend callback as the payment is not in a final state.")
		return
	}
	s.sends.Go(func() { s.deliver(s.depositNotice(d), 1, "", true) })
	writeJSON(w, http.StatusOK, answer{ID: idOf(id), Status: "ACCEPTED"})
}

// testWallet opens a sandbox test number's wallet well funded, or tops up one that exists, so its
// documented outcome never turns into INSUFFICIENT_BALANCE.
func (s *Service) testWallet(ctx context.Context, op bank.Operator, wallet string, amount int64) error {
	const funds = 1_000_000_000
	_, err := s.books.OpenCustomer(ctx, op, wallet, currency, funds)
	if !errors.Is(err, bank.ErrExists) {
		return err
	}
	a, err := s.books.FindAccount(ctx, op, bank.CustomerAccount, wallet, currency)
	if err != nil || a.Balance >= amount {
		return err
	}
	_, err = s.books.Fund(ctx, a.ID, funds)
	return err
}
