package phone

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/clock"
)

type nothingWaits struct{ Operator }

func (nothingWaits) Prompts(context.Context, string) ([]bank.Prompt, error) { return nil, nil }

func linkService(t *testing.T) (*Service, *clock.Manual) {
	t.Helper()
	c := clock.NewManual(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC))
	books, err := bank.Open(context.Background(), filepath.Join(t.TempDir(), "l.db"), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = books.Close() })
	s, err := New(context.Background(), books, map[bank.Operator]Operator{bank.MTN: nothingWaits{}, bank.Airtel: nothingWaits{}},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return s, c
}

func TestALinkNeedsAKnownOperatorADigitNumberAndAPlainOrigin(t *testing.T) {
	s, _ := linkService(t)
	ctx := context.Background()
	good := Link{Operator: bank.MTN, Number: "242061234567", Origin: "https://kitemo.example"}
	for _, l := range []Link{
		{Operator: "orange", Number: good.Number, Origin: good.Origin},
		{Operator: bank.MTN, Number: "", Origin: good.Origin},
		{Operator: bank.MTN, Number: "+242061234567", Origin: good.Origin},
	} {
		if _, _, err := s.NewLink(ctx, l); !errors.As(err, new(InvalidLink)) {
			t.Errorf("%+v: %v", l, err)
		}
	}
	for _, origin := range []string{"", "kitemo.example", "http://kitemo.example", "https://kitemo.example/pay",
		"https://kitemo.example?x=1", "https://kitemo.example#top", "https://me@kitemo.example", "ftp://kitemo.example",
		"https://kitemo.example:99999", "https://kitemo.example:", "https://kitemo.example; script-src *",
		"https://kitemo.example 'self'", "javascript:alert(1)", "http://localhost.evil.example"} {
		l := good
		l.Origin = origin
		if _, _, err := s.NewLink(ctx, l); !errors.As(err, new(InvalidLink)) {
			t.Errorf("origin %q: %v", origin, err)
		}
	}
	for origin, want := range map[string]string{
		"https://Kitemo.Example/":     "https://kitemo.example",
		"https://kitemo.example:8443": "https://kitemo.example:8443",
		"http://localhost:5173":       "http://localhost:5173",
		"http://127.0.0.1":            "http://127.0.0.1",
	} {
		l := good
		l.Origin = origin
		path, got, err := s.NewLink(ctx, l)
		if err != nil || got.Origin != want || !strings.HasPrefix(path, embedBase) {
			t.Errorf("origin %q: %q %q %v", origin, path, got.Origin, err)
		}
	}
}

func TestALinkLastsOneApprovalWindowAndIsPrunedAfterItsCap(t *testing.T) {
	s, c := linkService(t)
	ctx := context.Background()
	path, l, err := s.NewLink(ctx, Link{Workspace: 7, Operator: bank.Airtel, Number: "055000001", Origin: "http://localhost:5173"})
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimPrefix(path, embedBase)
	if !l.ExpiresAt.Equal(l.CreatedAt.Add(5 * time.Minute)) {
		t.Fatalf("expires %v, made %v", l.ExpiresAt, l.CreatedAt)
	}
	if _, err := s.store.link(ctx, tokenHash(token)); !errors.Is(err, errNoLink) {
		t.Errorf("the stored hash opens a link: %v", err)
	}

	c.Advance(5*time.Minute - time.Second)
	got, _, err := s.visible(ctx, token)
	if err != nil || got.Workspace != 7 || got.Operator != bank.Airtel || got.Number != "055000001" {
		t.Fatalf("before the end: %+v %v", got, err)
	}
	c.Advance(time.Second)
	if _, _, err := s.visible(ctx, token); !errors.Is(err, errNoLink) {
		t.Fatalf("at the end: %v", err)
	}
	if err := s.PruneLinks(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.link(ctx, token); err != nil {
		t.Fatalf("pruned before its cap: %v", err)
	}
	c.Advance(24*time.Hour - 5*time.Minute)
	if err := s.PruneLinks(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.link(ctx, token); !errors.Is(err, errNoLink) {
		t.Fatalf("kept after its cap: %v", err)
	}
}
