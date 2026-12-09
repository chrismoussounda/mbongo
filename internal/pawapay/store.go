package pawapay

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/migrate"
)

const schema = `
CREATE TABLE pawapay_accounts (
    id               TEXT PRIMARY KEY,
    token            TEXT NOT NULL UNIQUE,
    name             TEXT NOT NULL,
    callback_url     TEXT NOT NULL,
    signed_callbacks INTEGER NOT NULL DEFAULT 0,
    auto_approve     INTEGER NOT NULL DEFAULT 0,
    off              INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE pawapay_keys (
    id          TEXT PRIMARY KEY,
    private_der BLOB NOT NULL
);
CREATE TABLE pawapay_deposits (
    deposit_id          TEXT NOT NULL,
    account_id          TEXT NOT NULL REFERENCES pawapay_accounts (id),
    provider            TEXT NOT NULL,
    phone               TEXT NOT NULL,
    amount              INTEGER NOT NULL,
    currency            TEXT NOT NULL,
    customer_message    TEXT NOT NULL,
    client_reference_id TEXT NOT NULL DEFAULT '',
    metadata            TEXT NOT NULL DEFAULT '',
    transaction_id      TEXT REFERENCES transactions (id),
    failure_code        TEXT NOT NULL DEFAULT '',
    reconciling_until   TEXT NOT NULL DEFAULT '',
    provider_tx_id      TEXT NOT NULL,
    created_at          TEXT NOT NULL,
    notified            INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, deposit_id)
);
CREATE INDEX pawapay_deposits_account ON pawapay_deposits (account_id, created_at);
CREATE UNIQUE INDEX pawapay_deposits_transaction ON pawapay_deposits (transaction_id) WHERE transaction_id IS NOT NULL;
`

// payoutsSchema holds payouts and refunds: a refund is a payout to the payer of a deposit.
const payoutsSchema = `
CREATE TABLE pawapay_payouts (
    kind                TEXT NOT NULL,
    payout_id           TEXT NOT NULL,
    account_id          TEXT NOT NULL REFERENCES pawapay_accounts (id),
    deposit_id          TEXT NOT NULL DEFAULT '',
    provider            TEXT NOT NULL,
    phone               TEXT NOT NULL,
    amount              INTEGER NOT NULL,
    currency            TEXT NOT NULL,
    customer_message    TEXT NOT NULL,
    client_reference_id TEXT NOT NULL DEFAULT '',
    metadata            TEXT NOT NULL DEFAULT '',
    transaction_id      TEXT REFERENCES transactions (id),
    failure_code        TEXT NOT NULL DEFAULT '',
    reconciling_until   TEXT NOT NULL DEFAULT '',
    enqueued            INTEGER NOT NULL DEFAULT 0,
    provider_tx_id      TEXT NOT NULL,
    created_at          TEXT NOT NULL,
    notified            INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account_id, kind, payout_id)
);
CREATE INDEX pawapay_payouts_deposit ON pawapay_payouts (account_id, deposit_id) WHERE deposit_id <> '';
CREATE UNIQUE INDEX pawapay_payouts_transaction ON pawapay_payouts (transaction_id) WHERE transaction_id IS NOT NULL;
`

const lastUsedSchema = `
ALTER TABLE pawapay_accounts ADD COLUMN last_used_at INTEGER NOT NULL DEFAULT 0;
`

var (
	ErrNotFound  = errors.New("pawapay: not found")
	errDuplicate = errors.New("pawapay: depositId already used")
)

type store struct {
	db    *sql.DB
	books *bank.Bank
}

func newStore(ctx context.Context, books *bank.Bank) (*store, error) {
	if err := migrate.Run(ctx, books.DB(), "pawapay", []string{schema, payoutsSchema, lastUsedSchema}); err != nil {
		return nil, err
	}
	// Accounts from before last_used_at start from now on Mbongo's clock, not SQLite's, so none is idle at once.
	if _, err := books.DB().ExecContext(ctx, "UPDATE pawapay_accounts SET last_used_at = ? WHERE last_used_at = 0",
		books.Clock().Now().Unix()); err != nil {
		return nil, err
	}
	return &store{db: books.DB(), books: books}, nil
}

// addAccount also opens the account's collection wallet at each operator, as pawaPay holds one with each.
// The wallets come first: if one fails, no account is saved, so no token is left that can't take deposits.
// A wallet left over from such a failure belongs to no account and is never used.
func (s *store) addAccount(ctx context.Context, a Account) error {
	for _, p := range providers {
		if _, err := s.books.OpenMerchant(ctx, p.operator, merchantName(a.ID), currency, 0); err != nil {
			return err
		}
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO pawapay_accounts (id, token, name, callback_url, signed_callbacks,
		auto_approve, last_used_at) VALUES (?, ?, ?, ?, ?, ?, ?)`, a.ID, a.Token, a.Name, a.CallbackURL, a.SignedCallbacks,
		a.AutoApprove, s.books.Clock().Now().Unix())
	return err
}

const accountColumns = "id, token, name, callback_url, signed_callbacks, auto_approve, off, last_used_at"

func (s *store) accountWhere(ctx context.Context, where string, arg any) (Account, error) {
	var a Account
	var used int64
	err := s.db.QueryRowContext(ctx, "SELECT "+accountColumns+" FROM pawapay_accounts WHERE "+where, arg).
		Scan(&a.ID, &a.Token, &a.Name, &a.CallbackURL, &a.SignedCallbacks, &a.AutoApprove, &a.Off, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	a.LastUsed = time.Unix(used, 0).UTC()
	return a, err
}

func (s *store) touch(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE pawapay_accounts SET last_used_at = ? WHERE id = ?", s.books.Clock().Now().Unix(), id)
	return err
}

func (s *store) account(ctx context.Context, id string) (Account, error) {
	return s.accountWhere(ctx, "id = ?", id)
}

func (s *store) accountByToken(ctx context.Context, token string) (Account, error) {
	if token == "" {
		return Account{}, ErrNotFound
	}
	return s.accountWhere(ctx, "token = ?", token)
}

type deposit struct {
	ID                string
	AccountID         string
	Provider          string
	Phone             string
	Amount            int64
	Currency          string
	CustomerMessage   string
	ClientReferenceID string
	Metadata          string
	TransactionID     sql.NullString
	FailureCode       string
	ReconcilingUntil  string
	ProviderTxID      string
	CreatedAt         time.Time
}

const depositColumns = `deposit_id, account_id, provider, phone, amount, currency, customer_message, client_reference_id,
	metadata, transaction_id, failure_code, reconciling_until, provider_tx_id, created_at`

func insertDeposit(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, d deposit) error {
	_, err := q.ExecContext(ctx, "INSERT INTO pawapay_deposits ("+depositColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		d.ID, d.AccountID, d.Provider, d.Phone, d.Amount, d.Currency, d.CustomerMessage, d.ClientReferenceID, d.Metadata,
		d.TransactionID, d.FailureCode, d.ReconcilingUntil, d.ProviderTxID, d.CreatedAt.UTC().Format(bank.TimeLayout))
	if isUnique(err) {
		return errDuplicate
	}
	return err
}

func (s *store) depositWhere(ctx context.Context, where string, args ...any) (deposit, error) {
	var (
		d       deposit
		created string
	)
	err := s.db.QueryRowContext(ctx, "SELECT "+depositColumns+" FROM pawapay_deposits WHERE "+where, args...).Scan(
		&d.ID, &d.AccountID, &d.Provider, &d.Phone, &d.Amount, &d.Currency, &d.CustomerMessage, &d.ClientReferenceID,
		&d.Metadata, &d.TransactionID, &d.FailureCode, &d.ReconcilingUntil, &d.ProviderTxID, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, err
	}
	d.CreatedAt, err = time.Parse(bank.TimeLayout, created)
	return d, err
}

// deposit finds one of the account's deposits. Each account has its own depositIds, so accounts sharing
// one Mbongo never clash, and another account's deposit is not found, as at pawaPay.
func (s *store) deposit(ctx context.Context, accountID, id string) (deposit, error) {
	return s.depositWhere(ctx, "account_id = ? AND deposit_id = ?", accountID, id)
}

// markNotified reports whether this call is the one that should send the callback.
func (s *store) markNotified(ctx context.Context, accountID, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, "UPDATE pawapay_deposits SET notified = 1 WHERE account_id = ? AND deposit_id = ? AND notified = 0",
		accountID, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

type payout struct {
	Kind              kind
	ID                string
	AccountID         string
	DepositID         string
	Provider          string
	Phone             string
	Amount            int64
	Currency          string
	CustomerMessage   string
	ClientReferenceID string
	Metadata          string
	TransactionID     sql.NullString
	FailureCode       string
	ReconcilingUntil  string
	Enqueued          bool
	ProviderTxID      string
	CreatedAt         time.Time
}

const payoutColumns = `kind, payout_id, account_id, deposit_id, provider, phone, amount, currency, customer_message,
	client_reference_id, metadata, transaction_id, failure_code, reconciling_until, enqueued, provider_tx_id, created_at`

func insertPayout(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, p payout) error {
	_, err := q.ExecContext(ctx, "INSERT INTO pawapay_payouts ("+payoutColumns+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
		p.Kind.name, p.ID, p.AccountID, p.DepositID, p.Provider, p.Phone, p.Amount, p.Currency, p.CustomerMessage,
		p.ClientReferenceID, p.Metadata, p.TransactionID, p.FailureCode, p.ReconcilingUntil, p.Enqueued, p.ProviderTxID,
		p.CreatedAt.UTC().Format(bank.TimeLayout))
	if isUnique(err) {
		return errDuplicate
	}
	return err
}

func scanPayout(row interface{ Scan(...any) error }) (payout, error) {
	var (
		p             payout
		kind, created string
	)
	err := row.Scan(&kind, &p.ID, &p.AccountID, &p.DepositID, &p.Provider, &p.Phone, &p.Amount, &p.Currency,
		&p.CustomerMessage, &p.ClientReferenceID, &p.Metadata, &p.TransactionID, &p.FailureCode, &p.ReconcilingUntil,
		&p.Enqueued, &p.ProviderTxID, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.Kind = refundKind
	if kind == payoutKind.name {
		p.Kind = payoutKind
	}
	p.CreatedAt, err = time.Parse(bank.TimeLayout, created)
	return p, err
}

func (s *store) payoutWhere(ctx context.Context, where string, args ...any) (payout, error) {
	return scanPayout(s.db.QueryRowContext(ctx, "SELECT "+payoutColumns+" FROM pawapay_payouts WHERE "+where, args...))
}

func (s *store) payout(ctx context.Context, k kind, accountID, id string) (payout, error) {
	return s.payoutWhere(ctx, "account_id = ? AND kind = ? AND payout_id = ?", accountID, k.name, id)
}

func (s *store) markPayoutNotified(ctx context.Context, p payout) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE pawapay_payouts SET notified = 1
		WHERE account_id = ? AND kind = ? AND payout_id = ? AND notified = 0`, p.AccountID, p.Kind.name, p.ID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *store) setPayoutFailure(ctx context.Context, p payout, code string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE pawapay_payouts SET failure_code = ? WHERE account_id = ? AND kind = ? AND payout_id = ?",
		code, p.AccountID, p.Kind.name, p.ID)
	return err
}

// signingKey is the one key callbacks are signed with, made on first use and kept, so a client's
// copy of the public key stays good across restarts.
func (s *store) signingKey(ctx context.Context) (*ecdsa.PrivateKey, error) {
	var der []byte
	err := s.db.QueryRowContext(ctx, "SELECT private_der FROM pawapay_keys WHERE id = ?", keyID).Scan(&der)
	if errors.Is(err, sql.ErrNoRows) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		if der, err = x509.MarshalECPrivateKey(k); err != nil {
			return nil, err
		}
		if _, err := s.db.ExecContext(ctx, "INSERT INTO pawapay_keys (id, private_der) VALUES (?, ?) ON CONFLICT DO NOTHING",
			keyID, der); err != nil {
			return nil, err
		}
		if err := s.db.QueryRowContext(ctx, "SELECT private_der FROM pawapay_keys WHERE id = ?", keyID).Scan(&der); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return x509.ParseECPrivateKey(der)
}

func isUnique(err error) bool {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return false
	}
	return e.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE || e.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
