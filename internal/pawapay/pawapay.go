// Package pawapay answers like pawaPay's merchant API v2, for deposits from MTN and Airtel Congo
// wallets. docs/pawapay.md says where each behaviour comes from.
package pawapay

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/faults"
	"github.com/chrismoussounda/mbongo/internal/report"
)

const (
	country  = "COG"
	currency = "XAF"
	keyID    = "HTTP_EC_P256_KEY:1"
	maxBody  = 64 << 10
	// approvalWindow is how long the payer has to enter their PIN; pawaPay does not say, so it is
	// the same as Mbongo's MTN and Airtel prompts.
	approvalWindow = 5 * time.Minute
	forever        = 100 * 365 * 24 * time.Hour
	// reconcilingFor is how long a deposit an ambiguous rule hits stays IN_RECONCILIATION when the rule
	// gives no delay.
	reconcilingFor = 3 * time.Minute
)

var ErrDecided = errors.New("pawapay: only a deposit waiting for the payer can be approved or refused")

// provider is one operator pawaPay reaches in Congo, with its limits as the sandbox's active-conf gives them.
type provider struct {
	code, displayName, logo string
	operator                bank.Operator
	min, max                int64
	pinPromptRevivable      bool
	shortCode               string
}

var providers = []provider{
	{code: "AIRTEL_COG", displayName: "Airtel", logo: "https://static-content.pawapay.io/provider_logos/airtel.png",
		operator: bank.Airtel, min: 10, max: 1500000},
	{code: "MTN_MOMO_COG", displayName: "MTN", logo: "https://static-content.pawapay.io/provider_logos/mtn.png",
		operator: bank.MTN, min: 1, max: 1000000, pinPromptRevivable: true, shortCode: "*105#"},
}

func providerByCode(code string) (provider, bool) {
	for _, p := range providers {
		if p.code == code {
			return p, true
		}
	}
	return provider{}, false
}

// Account is what pawaPay's dashboard gives a merchant: an API token and the settings that go with it.
type Account struct {
	ID              string `json:"id"`
	Token           string `json:"token"`
	Name            string `json:"name"`
	CallbackURL     string `json:"callback_url"`
	SignedCallbacks bool   `json:"signed_callbacks"`
	AutoApprove     bool   `json:"auto_approve"`
	Off             bool   `json:"off,omitempty"`
	// LastUsed is when the token last worked, kept to the hour, so the demo can switch off idle accounts.
	LastUsed time.Time `json:"-"`
}

// Sender delivers a callback and returns the HTTP status the receiver answered.
type Sender func(ctx context.Context, url string, header http.Header, body []byte) (int, error)

type Service struct {
	store       *store
	books       *bank.Bank
	logger      *slog.Logger
	send        Sender
	sends       sync.WaitGroup
	mu          sync.Mutex
	closed      bool
	chains      map[string]*pending
	gen         int64
	faults      *faults.Injector
	journal     *report.Recorder
	autoApprove bool
}

// New sends callbacks with send, or by HTTP POST when send is nil.
func New(ctx context.Context, books *bank.Bank, logger *slog.Logger, send Sender) (*Service, error) {
	st, err := newStore(ctx, books)
	if err != nil {
		return nil, err
	}
	if send == nil {
		send = post(callbackClient())
	}
	s := &Service{store: st, books: books, logger: logger, send: send, chains: map[string]*pending{}}
	books.OnSettled(s.settled)
	return s, nil
}

func callbackClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	t.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: t}
}

func post(client *http.Client) Sender {
	return func(ctx context.Context, u string, header http.Header, body []byte) (int, error) {
		// The URL is the one set for the account through the admin API, as in pawaPay's dashboard.
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body)) //nolint:gosec // G704, see above
		if err != nil {
			return 0, err
		}
		req.Header = header
		res, err := client.Do(req) //nolint:gosec // G704, see above
		if err != nil {
			return 0, err
		}
		return res.StatusCode, res.Body.Close()
	}
}

func (s *Service) AutoApproveAll(on bool) *Service {
	s.autoApprove = on
	return s
}

func (s *Service) WithFaults(in *faults.Injector) *Service {
	s.faults = in
	return s
}

func (s *Service) WithReport(rec *report.Recorder) *Service {
	s.journal = rec
	return s
}

// Routes registers pawaPay's paths. Each one can be made to fail by a rule naming its operation,
// as faults.Operations lists them.
func (s *Service) Routes(mux *http.ServeMux) {
	handle := func(pattern, operation string, h func(http.ResponseWriter, *http.Request, Account)) {
		_, path, _ := strings.Cut(pattern, " ")
		mux.Handle(pattern, s.journal.Wrap("pawapay", operation, s.describe,
			s.faults.Wrap("pawapay", operation, answers{kindOfPath(path)}, s.caller, s.authorized(h))))
	}
	handle("POST /v2/deposits", "deposit", s.initiate)
	handle("GET /v2/deposits/{id}", "status", s.status)
	handle("POST /v2/deposits/resend-callback/{id}", "resend", s.resend)
	handle("POST /v2/payouts", "payout", s.initiateHandler(payoutKind))
	handle("POST /v2/payouts/bulk", "bulkpayout", s.bulk)
	handle("GET /v2/payouts/{id}", "payoutstatus", s.payoutStatus(payoutKind))
	handle("POST /v2/payouts/resend-callback/{id}", "payoutresend", s.payoutResend(payoutKind))
	handle("POST /v2/payouts/fail-enqueued/{id}", "payoutcancel", s.failEnqueued(payoutKind))
	handle("POST /v2/refunds", "refund", s.initiateHandler(refundKind))
	handle("GET /v2/refunds/{id}", "refundstatus", s.payoutStatus(refundKind))
	handle("POST /v2/refunds/resend-callback/{id}", "refundresend", s.payoutResend(refundKind))
	handle("POST /v2/refunds/fail-enqueued/{id}", "refundcancel", s.failEnqueued(refundKind))
	handle("GET /v2/active-conf", "activeconf", s.activeConf)
	handle("GET /v2/wallet-balances", "balance", s.walletBalances)
	handle("POST /v2/predict-provider", "predict", s.predict)
	handle("GET /v2/public-key/http", "keys", s.publicKeys)
}

// CreateAccount registers a merchant with its token and its collection wallets at MTN and Airtel.
func (s *Service) CreateAccount(ctx context.Context, a Account) (Account, error) {
	a.ID, a.Token = newUUID(), randomHex(32)
	return a, s.store.addAccount(ctx, a)
}

func (s *Service) Account(ctx context.Context, id string) (Account, error) {
	return s.store.account(ctx, id)
}

// updates holds one fixed statement per account flag, so no column name is ever built into SQL.
var updates = map[string]string{
	"off":              "UPDATE pawapay_accounts SET off = ? WHERE id = ?",
	"auto_approve":     "UPDATE pawapay_accounts SET auto_approve = ? WHERE id = ?",
	"signed_callbacks": "UPDATE pawapay_accounts SET signed_callbacks = ? WHERE id = ?",
}

func (s *Service) update(ctx context.Context, id, column string, on bool) error {
	res, err := s.store.db.ExecContext(ctx, updates[column], on, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetOff stops the token working, as revoking it in the dashboard does. Turning it back on counts
// as a use, so an idle account is not switched off again at once.
func (s *Service) SetOff(ctx context.Context, id string, off bool) error {
	if err := s.update(ctx, id, "off", off); err != nil || off {
		return err
	}
	return s.store.touch(ctx, id)
}

func (s *Service) SetAutoApprove(ctx context.Context, id string, on bool) error {
	return s.update(ctx, id, "auto_approve", on)
}

func (s *Service) SetSignedCallbacks(ctx context.Context, id string, on bool) error {
	return s.update(ctx, id, "signed_callbacks", on)
}

// Numbers takes the phones from deposits, payouts and refunds alike.
func (s *Service) Numbers(ctx context.Context, accountID string) ([]Number, error) {
	rows, err := s.store.db.QueryContext(ctx, `SELECT provider, phone FROM pawapay_deposits WHERE account_id = ?
		UNION SELECT provider, phone FROM pawapay_payouts WHERE account_id = ? ORDER BY 1, 2`, accountID, accountID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Number
	for rows.Next() {
		var code, phone string
		if err := rows.Scan(&code, &phone); err != nil {
			return nil, err
		}
		if p, ok := providerByCode(code); ok {
			out = append(out, Number{p.operator, walletName(p, phone)})
		}
	}
	return out, rows.Err()
}

type Number struct {
	Operator bank.Operator
	Phone    string
}

// Balances are the account's collection wallets, one per operator.
func (s *Service) Balances(ctx context.Context, id string) ([]bank.Account, error) {
	var list []bank.Account
	for _, p := range providers {
		a, err := s.books.FindAccount(ctx, p.operator, bank.MerchantAccount, merchantName(id), currency)
		if err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, nil
}

func ProviderCode(op bank.Operator) string {
	for _, p := range providers {
		if p.operator == op {
			return p.code
		}
	}
	return ""
}

func merchantName(accountID string) string { return "pawapay:" + accountID }

// Approve is the payer's yes on their phone; it also sends the callback.
func (s *Service) Approve(ctx context.Context, accountID, depositID string) error {
	return s.decide(ctx, accountID, depositID, func(txID string) error {
		_, err := s.books.Approve(ctx, txID)
		return err
	})
}

func (s *Service) Refuse(ctx context.Context, accountID, depositID string) error {
	return s.decide(ctx, accountID, depositID, func(txID string) error {
		_, err := s.books.Refuse(ctx, txID, bank.ReasonRefused)
		return err
	})
}

func (s *Service) decide(ctx context.Context, accountID, depositID string, f func(string) error) error {
	d, err := s.store.deposit(ctx, accountID, depositID)
	if err != nil {
		return err
	}
	if !d.TransactionID.Valid || d.ReconcilingUntil == reconcilingForever {
		return ErrDecided
	}
	if err := f(d.TransactionID.String); errors.Is(err, bank.ErrDecided) {
		return ErrDecided
	} else if err != nil {
		return err
	}
	s.notify(d)
	return nil
}

// settled sends the callback of a deposit whose payer never answered, or of a payout that never
// ran: pawaPay calls back on every final status. Other outcomes are sent where they are decided.
func (s *Service) settled(ctx context.Context, t bank.Transaction) {
	if t.Status != bank.Expired {
		return
	}
	if d, err := s.store.depositWhere(ctx, "transaction_id = ?", t.ID); err == nil {
		s.notify(d)
	} else if p, err := s.store.payoutWhere(ctx, "transaction_id = ?", t.ID); err == nil {
		s.announce(s.payoutNotice(p))
	}
}

// Wait returns once callbacks already started are delivered or have failed.
func (s *Service) Wait() { s.sends.Wait() }

// Close drops the planned retries and late callbacks, then waits for those under way.
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	for _, p := range s.chains {
		if p.timer != nil {
			p.timer.Stop()
		}
	}
	s.mu.Unlock()
	s.sends.Wait()
}

// Phone is the part of pawaPay a payer of one operator sees on their phone.
type Phone struct {
	s  *Service
	op bank.Operator
}

func (s *Service) Phone(op bank.Operator) Phone { return Phone{s, op} }

// reconcilingForever marks a sandbox test deposit or payout that stays IN_RECONCILIATION: nobody can answer it.
const reconcilingForever = "9999"

// displayedName is who a payer sees on the PIN prompt: pawaPay, which collects through its own
// account at each operator (docs and sandbox), not the merchant.
const displayedName = "PAWAPAY"

const waiting = `SELECT d.transaction_id, '` + displayedName + `', d.customer_message
	FROM pawapay_deposits d
	JOIN transactions t ON t.id = d.transaction_id
	JOIN accounts c ON c.id = t.customer_id
	WHERE t.status = 'pending' AND t.expires_at > ? AND t.operator = ?
	AND d.reconciling_until <> '` + reconcilingForever + `'`

func (p Phone) Prompts(ctx context.Context, phone string) ([]bank.Prompt, error) {
	return p.s.books.PromptsFrom(ctx, waiting+" AND c.name = ? ORDER BY t.created_at, t.id",
		p.s.books.Clock().Now().UTC().Format(bank.TimeLayout), p.op, phone)
}

func (p Phone) Waiting(ctx context.Context) ([]bank.Prompt, error) {
	return p.s.books.PromptsFrom(ctx, waiting+" ORDER BY t.created_at, t.id",
		p.s.books.Clock().Now().UTC().Format(bank.TimeLayout), p.op)
}

func (p Phone) Answer(ctx context.Context, transactionID string, approve bool) error {
	d, err := p.s.store.depositWhere(ctx, "transaction_id = ?", transactionID)
	if errors.Is(err, ErrNotFound) {
		return bank.ErrNotFound
	}
	if err != nil {
		return err
	}
	if approve {
		err = p.s.Approve(ctx, d.AccountID, d.ID)
	} else {
		err = p.s.Refuse(ctx, d.AccountID, d.ID)
	}
	if errors.Is(err, ErrDecided) {
		return bank.ErrDecided
	}
	return err
}

// Describe shows the name pawaPay displays to the payer or recipient, and the operator's own transaction id.
func (p Phone) Describe(ctx context.Context, t bank.Transaction) (counterparty, ref string, err error) {
	err = p.s.store.db.QueryRowContext(ctx, `SELECT a.name, d.provider_tx_id FROM pawapay_deposits d
		JOIN pawapay_accounts a ON a.id = d.account_id WHERE d.transaction_id = ?
		UNION ALL SELECT a.name, o.provider_tx_id FROM pawapay_payouts o
		JOIN pawapay_accounts a ON a.id = o.account_id WHERE o.transaction_id = ?`, t.ID, t.ID).Scan(&counterparty, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", bank.ErrNotFound
	}
	return counterparty, ref, err
}
