package phone

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
)

const (
	embedBase = "/_mbongo/embed/"
	// linkLife is the operators' approval window.
	linkLife = 5 * time.Minute
	// linkCap still ends links shown a test number's payment that never expires.
	linkCap = 24 * time.Hour
)

const linksSchema = `
CREATE TABLE phone_links (
    hash       TEXT    PRIMARY KEY,
    workspace  INTEGER NOT NULL,
    operator   TEXT    NOT NULL,
    number     TEXT    NOT NULL,
    origin     TEXT    NOT NULL,
    created_at TEXT    NOT NULL,
    expires_at TEXT    NOT NULL
);
`

// Link shows one number's prompts inside a page of Origin. Workspace 0 sees every client's prompts.
type Link struct {
	Workspace int64
	Operator  bank.Operator
	Number    string
	Origin    string
	CreatedAt time.Time
	ExpiresAt time.Time
}

type InvalidLink string

func (e InvalidLink) Error() string { return string(e) }

// NewLink returns the path of the embed page, which holds the only copy of its token.
func (s *Service) NewLink(ctx context.Context, l Link) (string, Link, error) {
	if _, ok := s.operators[l.Operator]; !ok {
		return "", l, InvalidLink("operator must be mtn or airtel")
	}
	if !digits(l.Number) {
		return "", l, InvalidLink("number must be the digits the payment request uses, such as 242061234567")
	}
	origin, ok := cleanOrigin(l.Origin)
	if !ok {
		return "", l, InvalidLink("origin must be https://host[:port], or http:// on localhost or 127.0.0.1, with no path")
	}
	l.Origin = origin
	l.CreatedAt = s.books.Clock().Now().UTC()
	l.ExpiresAt = l.CreatedAt.Add(linkLife)
	token := newToken()
	if _, err := s.store.db.ExecContext(ctx, `INSERT INTO phone_links
		(hash, workspace, operator, number, origin, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		tokenHash(token), l.Workspace, l.Operator, l.Number, l.Origin,
		l.CreatedAt.Format(bank.TimeLayout), l.ExpiresAt.Format(bank.TimeLayout)); err != nil {
		return "", l, err
	}
	return embedBase + token, l, nil
}

var errNoLink = errors.New("phone: no such link")

// link finds a link by its token, expired or not.
func (s *store) link(ctx context.Context, token string) (Link, error) {
	var l Link
	var created, expires string
	err := s.db.QueryRowContext(ctx, `SELECT workspace, operator, number, origin, created_at, expires_at
		FROM phone_links WHERE hash = ?`, tokenHash(token)).Scan(&l.Workspace, &l.Operator, &l.Number, &l.Origin, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return l, errNoLink
	}
	if err != nil {
		return l, err
	}
	if l.CreatedAt, err = time.Parse(bank.TimeLayout, created); err != nil {
		return l, err
	}
	l.ExpiresAt, err = time.Parse(bank.TimeLayout, expires)
	return l, err
}

func (s *store) extend(ctx context.Context, token string, until time.Time) error {
	_, err := s.db.ExecContext(ctx, "UPDATE phone_links SET expires_at = ? WHERE hash = ?",
		until.UTC().Format(bank.TimeLayout), tokenHash(token))
	return err
}

// PruneLinks drops links past their cap, which no payment can extend any more.
func (s *Service) PruneLinks(ctx context.Context) error {
	_, err := s.store.db.ExecContext(ctx, "DELETE FROM phone_links WHERE created_at <= ?",
		s.books.Clock().Now().Add(-linkCap).UTC().Format(bank.TimeLayout))
	return err
}

// cleanOrigin keeps an origin as a browser sends it, since it ends up in a frame-ancestors header.
func cleanOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Opaque != "" || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case u.Scheme == "http" && host != "localhost" && host != "127.0.0.1":
		return "", false
	case u.Scheme != "http" && u.Scheme != "https":
		return "", false
	case host == "" || strings.Trim(host, "abcdefghijklmnopqrstuvwxyz0123456789-.") != "":
		return "", false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || !digits(port) || n < 1 || n > 65535 {
			return "", false
		}
		host += ":" + port
	} else if strings.HasSuffix(u.Host, ":") {
		return "", false
	}
	return u.Scheme + "://" + host, true
}

func digits(s string) bool {
	return s != "" && len(s) <= 20 && strings.Trim(s, "0123456789") == ""
}

func newToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
