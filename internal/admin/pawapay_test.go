package admin_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/chrismoussounda/mbongo/internal/admin"
	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/clock"
	"github.com/chrismoussounda/mbongo/internal/pawapay"
)

func TestPawapayRoutesTakeTheOwnersWorkspaceToken(t *testing.T) {
	ctx := context.Background()
	books, err := bank.Open(ctx, filepath.Join(t.TempDir(), "p.db"), clock.NewManual(time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := pawapay.New(ctx, books, logger, func(context.Context, string, http.Header, []byte) (int, error) { return 200, nil })
	if err != nil {
		t.Fatal(err)
	}
	mine, err := svc.CreateAccount(ctx, pawapay.Account{Name: "mine"})
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := svc.CreateAccount(ctx, pawapay.Account{Name: "theirs"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	admin.PawapayRoutes(mux, "", owners{"ws pawapay " + mine.ID: true}, svc, logger)
	e := &env{t: t, server: httptest.NewServer(mux)}
	t.Cleanup(func() { e.server.Close(); svc.Wait(); _ = books.Close() })
	ws := map[string]string{"Authorization": "Bearer ws"}
	fund := map[string]string{"provider": "MTN_MOMO_COG", "amount": "1000"}

	if status, out := e.call(http.MethodPost, "/_mbongo/pawapay/"+mine.ID+"/fund", ws, fund); status != http.StatusOK || out["balance"] != "1000" {
		t.Errorf("own account: %d %v", status, out)
	}
	if status, _ := e.call(http.MethodPost, "/_mbongo/pawapay/"+theirs.ID+"/fund", ws, fund); status != http.StatusUnauthorized {
		t.Errorf("another account: %d", status)
	}
	if status, _ := e.call(http.MethodPost, "/_mbongo/pawapay/"+mine.ID+"/deposits/nope/approve", ws, nil); status != http.StatusNotFound {
		t.Errorf("approve an unknown deposit: %d", status)
	}
	if status, _ := e.call(http.MethodPost, "/_mbongo/pawapay/accounts", ws, map[string]string{"name": "x"}); status != http.StatusNotFound {
		t.Errorf("a workspace token makes accounts: %d", status)
	}
}
