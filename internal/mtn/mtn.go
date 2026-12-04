// Package mtn answers like MTN MoMo's Open API. docs/mtn.md says where each
// behaviour comes from.
package mtn

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/faults"
	"github.com/chrismoussounda/mbongo/internal/report"
)

const (
	collection   = "collection"
	disbursement = "disbursement"
	tokenTTL     = time.Hour
	// approvalWindow is how long a customer has to approve.
	approvalWindow = 5 * time.Minute
	maxBody        = 64 << 10
	// forever is the window of a payment a rule keeps stuck.
	forever = 100 * 365 * 24 * time.Hour
	// sandboxFloat is what a sandbox payout account starts with.
	sandboxFloat = 1_000_000_000_00
)

// Sandbox test numbers.
const (
	numberFails   = "46733123450"
	numberRejects = "46733123451"
	numberTimeout = "46733123452"
	numberPending = "46733123454"
)

type Service struct {
	store   *store
	books   *bank.Bank
	logger  *slog.Logger
	send    Sender
	sends   sync.WaitGroup
	faults  *faults.Injector
	journal *report.Recorder
	// autoApprove approves every client's requests, for self-hosted copies that skip the phone.
	autoApprove bool
	newUser     func(r *http.Request, subscription string) (done func(), err error)
}

// Sender delivers a callback and returns the HTTP status the receiver answered.
type Sender func(ctx context.Context, url string, body []byte) (int, error)

// New sends callbacks with send, or by HTTP PUT when send is nil.
func New(ctx context.Context, books *bank.Bank, logger *slog.Logger, send Sender) (*Service, error) {
	st, err := newStore(ctx, books)
	if err != nil {
		return nil, err
	}
	if send == nil {
		send = put(&http.Client{Timeout: 10 * time.Second})
	}
	return &Service{store: st, books: books, logger: logger, send: send}, nil
}

func (s *Service) PurgeTokens(ctx context.Context) error {
	_, err := s.store.purgeTokens(ctx, s.books.Clock().Now())
	return err
}

func put(client *http.Client) Sender {
	return func(ctx context.Context, u string, body []byte) (int, error) {
		// Calling a URL chosen by the client is the point of a callback; readRequest already
		// limits it to the host the API user registered, as MTN does.
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(body)) //nolint:gosec // G704, see above

		if err != nil {
			return 0, err
		}
		req.Header.Set("Content-Type", "application/json")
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

func (s *Service) SetAutoApprove(ctx context.Context, user string, on bool) error {
	res, err := s.store.db.ExecContext(ctx, "UPDATE mtn_api_users SET auto_approve = ? WHERE id = ?", on, user)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// WithNewUserCheck lets check refuse an API user a sandbox app creates, with the reason to send.
func (s *Service) WithNewUserCheck(check func(r *http.Request, subscription string) (done func(), err error)) *Service {
	s.newUser = check
	return s
}

func (s *Service) Numbers(ctx context.Context, client string) ([]string, error) {
	rows, err := s.store.db.QueryContext(ctx, `SELECT DISTINCT party_id FROM mtn_requests WHERE api_user = ? ORDER BY party_id`, client)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	numbers := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		numbers = append(numbers, n)
	}
	return numbers, rows.Err()
}

func (s *Service) WithFaults(in *faults.Injector) *Service {
	s.faults = in
	return s
}

// Routes registers MTN's paths. Each one can be made to fail by a rule naming its operation:
// apiuser, token, balance, accountholder, a payment operation, or status.
func (s *Service) Routes(mux *http.ServeMux) {
	handle := func(pattern, operation string, h http.HandlerFunc) {
		mux.Handle(pattern, s.journal.Wrap("mtn", operation, s.describe, s.faults.Wrap("mtn", operation, answers{}, s.caller, h)))
	}
	for _, prefix := range []string{"/v1_0/", "/collection/", "/disbursement/"} {
		mux.HandleFunc(prefix, gatewayNotFound)
	}
	handle("POST /v1_0/apiuser", "apiuser", s.createAPIUser)
	handle("GET /v1_0/apiuser/{id}", "apiuser", s.getAPIUser)
	handle("POST /v1_0/apiuser/{id}/apikey", "apiuser", s.createAPIKey)
	for _, product := range []string{collection, disbursement} {
		handle("POST /"+product+"/token/", "token", s.issueToken(product))
		handle("GET /"+product+"/v1_0/account/balance", "balance", s.authorized(product, s.balance()))
		handle("GET /"+product+"/v1_0/accountholder/{type}/{id}/active", "accountholder", s.authorized(product, s.accountHolder))
	}
	for _, op := range []operation{opRequestToPay, opTransfer, opDeposit, opRefund} {
		handle("POST /"+op.product+"/v1_0/"+op.name, op.name, s.authorized(op.product, s.create(op)))
		handle("GET /"+op.product+"/v1_0/"+op.name+"/{ref}", "status", s.authorized(op.product, s.status(op)))
	}
}

// CreateSubscription issues a subscription key, as MTN's portal does. Subscriptions with the
// same partner belong together, so payouts can refund that partner's collections; an empty
// partner makes the subscription a partner of its own.
func (s *Service) CreateSubscription(ctx context.Context, product, partner string) (string, error) {
	if product != collection && product != disbursement {
		return "", ErrUnknownProduct
	}
	return s.store.addSubscription(ctx, product, partner)
}

// CreateAPIUser makes a user with its key at once, as MTN's partner portal does for production.
func (s *Service) CreateAPIUser(ctx context.Context, subscription, callbackHost, environment string) (id, key string, err error) {
	if environment != Sandbox && environment != MTNCongo {
		return "", "", ErrUnknownEnvironment
	}
	if _, err := s.store.subscriptionProduct(ctx, subscription); err != nil {
		if errors.Is(err, ErrNotFound) {
			return "", "", ErrUnknownSubscription
		}
		return "", "", err
	}
	id, key = newUUID(), randomHex()
	err = s.store.addAPIUser(ctx, apiUser{ID: id, Subscription: subscription, CallbackHost: callbackHost,
		Environment: environment, APIKey: key})
	return id, key, err
}

type APIUser struct {
	ID, Environment, CallbackHost, APIKey string
	AutoApprove, Off                      bool
	LastToken                             time.Time
}

// APIUsers lists a subscription's users, oldest first, including those made through /v1_0/apiuser.
func (s *Service) APIUsers(ctx context.Context, subscription string) ([]APIUser, error) {
	rows, err := s.store.db.QueryContext(ctx, `SELECT id, environment, callback_host, api_key, auto_approve, off, last_token_at
		FROM mtn_api_users WHERE subscription = ? ORDER BY rowid`, subscription)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []APIUser
	for rows.Next() {
		var (
			u    APIUser
			last int64
		)
		if err := rows.Scan(&u.ID, &u.Environment, &u.CallbackHost, &u.APIKey, &u.AutoApprove, &u.Off, &last); err != nil {
			return nil, err
		}
		u.LastToken = time.Unix(last, 0).UTC()
		out = append(out, u)
	}
	return out, rows.Err()
}

// Off ends the live tokens; back on counts as a token just asked for, so it is not idle.
func (s *Service) SetOff(ctx context.Context, user string, off bool) error {
	res, err := s.store.db.ExecContext(ctx, `UPDATE mtn_api_users SET off = ?,
		last_token_at = CASE WHEN ? THEN last_token_at ELSE ? END WHERE id = ?`, off, off, s.books.Clock().Now().Unix(), user)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if !off {
		return nil
	}
	_, err = s.store.db.ExecContext(ctx, "DELETE FROM mtn_tokens WHERE api_user = ?", user)
	return err
}

func (s *Service) SubscriptionOf(ctx context.Context, apiUser string) (string, error) {
	u, err := s.store.apiUser(ctx, apiUser)
	return u.Subscription, err
}

// Account is where an API user's collections land and its payouts are paid from.
func (s *Service) Account(ctx context.Context, user string) (bank.Account, error) {
	return s.store.merchant(ctx, user)
}

func (s *Service) Fund(ctx context.Context, user string, amount int64) (bank.Account, error) {
	a, err := s.store.merchant(ctx, user)
	if err != nil {
		return a, err
	}
	return s.books.Fund(ctx, a.ID, amount)
}

// Approve also sends the callback.
func (s *Service) Approve(ctx context.Context, user, ref string) error {
	return s.decide(ctx, user, ref, func(u apiUser, op operation, id string) error {
		return s.approve(ctx, u, op, id)
	})
}

// Refuse also sends the callback.
func (s *Service) Refuse(ctx context.Context, user, ref string) error {
	return s.decide(ctx, user, ref, func(_ apiUser, _ operation, id string) error {
		_, err := s.books.Refuse(ctx, id, bank.ReasonRefused)
		return err
	})
}

func (s *Service) decide(ctx context.Context, user, ref string, f func(apiUser, operation, string) error) error {
	r, err := s.store.request(ctx, user, ref)
	if err != nil {
		return err
	}
	if !r.TransactionID.Valid {
		return bank.ErrDecided
	}
	u, err := s.store.apiUser(ctx, user)
	if err != nil {
		return err
	}
	op, err := operationNamed(r.Operation)
	if err != nil {
		return err
	}
	if err := f(u, op, r.TransactionID.String); err != nil {
		return err
	}
	s.notify(r)
	return nil
}

const waitingRequests = `SELECT r.transaction_id, s.partner, r.payer_message
	FROM mtn_requests r
	JOIN transactions t ON t.id = r.transaction_id
	JOIN mtn_api_users u ON u.id = r.api_user
	JOIN mtn_subscriptions s ON s.key = u.subscription
	WHERE r.operation = 'requesttopay' AND t.status = 'pending' AND t.expires_at > ?`

// Prompts are the requests to pay waiting for the payer's yes, oldest first.
func (s *Service) Prompts(ctx context.Context, phone string) ([]bank.Prompt, error) {
	return s.books.PromptsFrom(ctx, waitingRequests+" AND r.party_id = ? ORDER BY t.created_at, t.id",
		s.books.Clock().Now().UTC().Format(bank.TimeLayout), phone)
}

// Waiting is every number's prompts, oldest first.
func (s *Service) Waiting(ctx context.Context) ([]bank.Prompt, error) {
	return s.books.PromptsFrom(ctx, waitingRequests+" ORDER BY t.created_at, t.id",
		s.books.Clock().Now().UTC().Format(bank.TimeLayout))
}

// Answer is the payer's yes or no to a request to pay, given by its bank transaction; it
// also sends the callback.
func (s *Service) Answer(ctx context.Context, transactionID string, approve bool) error {
	var user, ref string
	err := s.store.db.QueryRowContext(ctx, `SELECT api_user, reference_id FROM mtn_requests
		WHERE transaction_id = ? AND operation = 'requesttopay'`, transactionID).Scan(&user, &ref)
	if errors.Is(err, sql.ErrNoRows) {
		return bank.ErrNotFound
	}
	if err != nil {
		return err
	}
	if approve {
		return s.Approve(ctx, user, ref)
	}
	return s.Refuse(ctx, user, ref)
}

// Describe is what the customer's phone shows about a transaction: the partner on the other
// side and MTN's reference for it.
func (s *Service) Describe(ctx context.Context, t bank.Transaction) (counterparty, ref string, err error) {
	err = s.store.db.QueryRowContext(ctx, `SELECT s.partner FROM mtn_requests r
		JOIN mtn_api_users u ON u.id = r.api_user
		JOIN mtn_subscriptions s ON s.key = u.subscription
		WHERE r.transaction_id = ?`, t.ID).Scan(&counterparty)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", bank.ErrNotFound
	}
	return counterparty, financialID(t.ID), err
}
