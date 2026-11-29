package report_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/clock"
	"github.com/chrismoussounda/mbongo/internal/report"
)

func setup(t *testing.T) (*report.Recorder, *clock.Manual) {
	t.Helper()
	rec, c, _ := setupDB(t)
	return rec, c
}

func setupDB(t *testing.T) (*report.Recorder, *clock.Manual, *sql.DB) {
	t.Helper()
	return setupLogged(t, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func setupLogged(t *testing.T, logger *slog.Logger) (*report.Recorder, *clock.Manual, *sql.DB) {
	t.Helper()
	ctx := context.Background()
	c := clock.NewManual(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	books, err := bank.Open(ctx, filepath.Join(t.TempDir(), "r.db"), c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = books.Close() })
	rec, err := report.New(ctx, books.DB(), c, logger)
	if err != nil {
		t.Fatal(err)
	}
	return rec, c, books.DB()
}

func describe(seen *report.Exchange) report.Describe {
	return func(_ context.Context, e report.Exchange) report.Call {
		*seen = e
		return report.Call{Client: e.Request.Header.Get("X-Client"), Reference: string(e.Body),
			Outcome: string(e.Answer)}
	}
}

func serve(h http.Handler, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/pay", strings.NewReader(body))
	r.Header.Set("X-Client", "app-1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func onlyCall(t *testing.T, rec *report.Recorder, run int64) report.Call {
	t.Helper()
	calls, err := rec.Calls(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("calls: %+v", calls)
	}
	return calls[0]
}

func TestRecordsACallAndLeavesItAlone(t *testing.T) {
	rec, c := setup(t)
	var seen report.Exchange
	h := rec.Wrap("mtn", "requesttopay", describe(&seen), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.Advance(250 * time.Millisecond)
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write(append([]byte("got "), b...))
	}))
	w := serve(h, "ref-1")
	if w.Code != http.StatusAccepted || w.Body.String() != "got ref-1" {
		t.Fatalf("the client's answer changed: %d %q", w.Code, w.Body)
	}
	got := onlyCall(t, rec, 1)
	if got.Client != "app-1" || got.Reference != "ref-1" || got.Outcome != "got ref-1" || got.Status != http.StatusAccepted ||
		got.Operator != "mtn" || got.Operation != "requesttopay" || got.Method != http.MethodPost || got.Path != "/pay" ||
		got.Millis != 250 || got.Run != 1 {
		t.Fatalf("recorded %+v", got)
	}
	if seen.Status != http.StatusAccepted {
		t.Fatalf("describe saw status %d", seen.Status)
	}
}

func TestADroppedAnswerIsRecordedAsNone(t *testing.T) {
	rec, _ := setup(t)
	var seen report.Exchange
	h := rec.Wrap("airtel", "collection", describe(&seen), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	defer func() {
		if err := recover(); err != http.ErrAbortHandler { //nolint:errorlint // recover returns the value itself
			t.Fatalf("panic not passed on: %v", err)
		}
		if got := onlyCall(t, rec, 1); got.Status != 0 {
			t.Fatalf("status %d", got.Status)
		}
	}()
	serve(h, "x")
}

func TestAFaultIsNoted(t *testing.T) {
	rec, _ := setup(t)
	var seen report.Exchange
	h := rec.Wrap("mtn", "transfer", describe(&seen), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		report.NoteFault(r.Context(), "rate_limited")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	serve(h, "x")
	if got := onlyCall(t, rec, 1); got.Fault != "rate_limited" || got.Status != http.StatusTooManyRequests {
		t.Fatalf("recorded %+v", got)
	}
}

func TestAnAnswerWithoutHeaderIs200(t *testing.T) {
	rec, _ := setup(t)
	var seen report.Exchange
	h := rec.Wrap("mtn", "balance", describe(&seen), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("{}"))
	}))
	serve(h, "")
	if got := onlyCall(t, rec, 1); got.Status != http.StatusOK {
		t.Fatalf("status %d", got.Status)
	}
}

func TestAnEmptyAnswerIs200UnlessTheClientHungUp(t *testing.T) {
	rec, _ := setup(t)
	var seen report.Exchange
	h := rec.Wrap("mtn", "balance", describe(&seen), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	serve(h, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/balance", nil))
	calls, err := rec.Calls(context.Background(), 1)
	if err != nil || len(calls) != 2 || calls[0].Status != http.StatusOK || calls[1].Status != 0 {
		t.Fatalf("calls %+v %v", calls, err)
	}
}

func TestRunsKeepTheirOwnTraffic(t *testing.T) {
	rec, c := setup(t)
	ctx := context.Background()
	var seen report.Exchange
	h := rec.Wrap("mtn", "status", describe(&seen), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	serve(h, "first")
	c.Advance(time.Minute)
	run, err := rec.NewRun(ctx, report.Scope{})
	if err != nil || run.ID != 2 {
		t.Fatalf("new run %+v %v", run, err)
	}
	serve(h, "second")
	if err := rec.Callback(ctx, report.Callback{Operator: "mtn", Client: "app-1", Reference: "second",
		Outcome: report.Successful, HTTPStatus: 500, At: c.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := onlyCall(t, rec, 1); got.Reference != "first" {
		t.Fatalf("run 1: %+v", got)
	}
	if got := onlyCall(t, rec, 2); got.Reference != "second" {
		t.Fatalf("run 2: %+v", got)
	}
	cbs, err := rec.Callbacks(ctx, 2)
	if err != nil || len(cbs) != 1 || cbs[0].HTTPStatus != 500 || cbs[0].Outcome != report.Successful {
		t.Fatalf("callbacks %+v %v", cbs, err)
	}
	if cbs, _ := rec.Callbacks(ctx, 1); len(cbs) != 0 {
		t.Fatalf("run 1 callbacks %+v", cbs)
	}
	runs, err := rec.Runs(ctx, report.Scope{})
	if err != nil || len(runs) != 2 || runs[0].ID != 2 || !runs[0].Started.Equal(c.Now()) {
		t.Fatalf("runs %+v %v", runs, err)
	}
	if latest, err := rec.Latest(ctx, report.Scope{}); err != nil || latest != 2 {
		t.Fatalf("latest %d %v", latest, err)
	}
	if _, err := rec.Calls(ctx, 9); err != report.ErrNoRun { //nolint:errorlint // returned as is
		t.Fatalf("unknown run: %v", err)
	}
}

func TestNilRecorderRecordsNothing(t *testing.T) {
	var rec *report.Recorder
	inner := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	if h := rec.Wrap("mtn", "x", nil, inner); h == nil {
		t.Fatal("no handler")
	}
	if err := rec.Callback(context.Background(), report.Callback{}); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyTheLastRunsAreKept(t *testing.T) {
	rec, c, db := setupDB(t)
	ctx := context.Background()
	var seen report.Exchange
	h := rec.Wrap("mtn", "status", describe(&seen), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for range report.KeptRuns + 1 {
		serve(h, "x")
		if err := rec.Callback(ctx, report.Callback{Operator: "mtn", Client: "app-1", At: c.Now()}); err != nil {
			t.Fatal(err)
		}
		if _, err := rec.NewRun(ctx, report.Scope{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := rec.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	runs, _ := rec.Runs(ctx, report.Scope{})
	if len(runs) != report.KeptRuns || runs[0].ID != report.KeptRuns+2 || runs[len(runs)-1].ID != 3 {
		t.Fatalf("runs %d, from %d to %d", len(runs), runs[len(runs)-1].ID, runs[0].ID)
	}
	if _, err := rec.Calls(ctx, 2); err != report.ErrNoRun { //nolint:errorlint // returned as is
		t.Fatalf("run 2: %v", err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM report_calls WHERE run < 3)
		+ (SELECT COUNT(*) FROM report_callbacks WHERE run < 3)`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("traffic of pruned runs: %d %v", left, err)
	}
	if calls, _ := rec.Calls(ctx, 3); len(calls) != 1 {
		t.Fatalf("run 3 lost its traffic: %+v", calls)
	}
}

func TestAHungUpClientIsStillNamed(t *testing.T) {
	rec, _ := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	h := rec.Wrap("mtn", "requesttopay", func(ctx context.Context, _ report.Exchange) report.Call {
		if ctx.Err() != nil {
			return report.Call{}
		}
		return report.Call{Client: "app-1"}
	}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { cancel() }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodPost, "/pay", nil))
	if got := onlyCall(t, rec, 1); got.Client != "app-1" || got.Status != 0 {
		t.Fatalf("recorded %+v", got)
	}
}

func TestACallNotRecordedIsLogged(t *testing.T) {
	var logs bytes.Buffer
	rec, _, db := setupLogged(t, slog.New(slog.NewTextHandler(&logs, nil)))
	var seen report.Exchange
	h := rec.Wrap("mtn", "balance", describe(&seen), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	if _, err := db.ExecContext(context.Background(), "DROP TABLE report_calls"); err != nil {
		t.Fatal(err)
	}
	if w := serve(h, "x"); w.Code != http.StatusTeapot {
		t.Fatalf("the answer changed: %d", w.Code)
	}
	if !strings.Contains(logs.String(), "call not recorded") {
		t.Fatalf("logs: %s", logs.String())
	}
}

func serveAs(h http.Handler, client, body string) {
	r := httptest.NewRequest(http.MethodPost, "/pay", strings.NewReader(body))
	r.Header.Set("X-Client", client)
	h.ServeHTTP(httptest.NewRecorder(), r)
}

func TestAClientsRunLeavesTheOtherClientsAlone(t *testing.T) {
	rec, _ := setup(t)
	ctx := context.Background()
	var seen report.Exchange
	h := rec.Wrap("mtn", "status", describe(&seen), http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	mine, theirs := report.Scope{Operator: "mtn", Client: "app-1"}, report.Scope{Operator: "mtn", Client: "app-2"}
	own, err := rec.NewRun(ctx, mine)
	if err != nil || own.Client != "app-1" {
		t.Fatalf("%+v %v", own, err)
	}
	serveAs(h, "app-1", "mine")
	serveAs(h, "app-2", "theirs")
	if err := rec.Callback(ctx, report.Callback{Operator: "mtn", Client: "app-2", Reference: "theirs"}); err != nil {
		t.Fatal(err)
	}
	if got := onlyCall(t, rec, own.ID); got.Reference != "mine" {
		t.Fatalf("app-1's run: %+v", got)
	}
	if got := onlyCall(t, rec, 1); got.Reference != "theirs" {
		t.Fatalf("app-2 stays in the run for everyone: %+v", got)
	}
	if cbs, _ := rec.Callbacks(ctx, 1); len(cbs) != 1 {
		t.Fatalf("app-2's callback: %+v", cbs)
	}
	if latest, _ := rec.Latest(ctx, theirs); latest != 1 {
		t.Fatalf("app-2's latest: %d", latest)
	}
	if runs, _ := rec.Runs(ctx, theirs); len(runs) != 1 {
		t.Fatalf("app-2 sees app-1's run: %+v", runs)
	}
	if latest, _ := rec.Latest(ctx, report.Scope{}); latest != 1 {
		t.Fatalf("everyone's latest: %d", latest)
	}
	if _, err := rec.Summarize(ctx, own.ID, nil, "mtn", "app-2"); !errors.Is(err, report.ErrNoRun) {
		t.Fatalf("app-2 reads app-1's run: %v", err)
	}

	everyone, _ := rec.NewRun(ctx, report.Scope{})
	serveAs(h, "app-1", "after")
	if got := onlyCall(t, rec, everyone.ID); got.Reference != "after" {
		t.Fatalf("a newer run for everyone takes app-1's calls too: %+v", got)
	}
	if runs, _ := rec.Runs(ctx, mine); len(runs) != 3 {
		t.Fatalf("app-1 sees its own runs and everyone's: %+v", runs)
	}
}

func TestPruneKeepsTheLastRunsOfEachClient(t *testing.T) {
	rec, _ := setup(t)
	ctx := context.Background()
	mine := report.Scope{Operator: "mtn", Client: "app-1"}
	for range report.KeptRuns + 2 {
		if _, err := rec.NewRun(ctx, report.Scope{}); err != nil {
			t.Fatal(err)
		}
	}
	first, _ := rec.NewRun(ctx, mine)
	if err := rec.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if runs, _ := rec.Runs(ctx, mine); len(runs) != report.KeptRuns+1 || runs[0].ID != first.ID {
		t.Fatalf("app-1's run went with everyone's old ones: %d runs", len(runs))
	}
}
