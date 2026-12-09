package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/chrismoussounda/mbongo/internal/report"
)

func (h *handler) ledgers() map[string]report.Ledger {
	ledgers := map[string]report.Ledger{"mtn": h.mtn, "airtel": h.airtel}
	if h.pawapay != nil {
		ledgers["pawapay"] = h.pawapay
	}
	return ledgers
}

func (h *handler) scope(w http.ResponseWriter, r *http.Request, c caller, s report.Scope) (report.Scope, bool) {
	switch {
	case !c.admin && s.Client == "":
		h.refuse(w, "a workspace token names one of its clients: operator and client")
		return s, false
	case s.Client != "" && !c.owns(h, r, s.Operator, s.Client):
		unauthorized(w)
		return s, false
	}
	return s, true
}

func queryScope(r *http.Request) report.Scope {
	q := r.URL.Query()
	return report.Scope{Operator: q.Get("operator"), Client: q.Get("client")}
}

// report answers 200 whatever it finds, so a test reads the counts instead of the status.
func (h *handler) report(w http.ResponseWriter, r *http.Request, c caller) {
	s, ok := h.scope(w, r, c, queryScope(r))
	if !ok {
		return
	}
	var run int64
	if raw := r.URL.Query().Get("run"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			h.refuse(w, "run must be a run number")
			return
		}
		run = n
	}
	summary, err := h.journal.Summarize(r.Context(), run, h.ledgers(), s.Operator, s.Client)
	if errors.Is(err, report.ErrNoRun) {
		reply(w, http.StatusNotFound, map[string]string{"error": "no such run"})
		return
	}
	if err != nil {
		h.internal(w, err)
		return
	}
	reply(w, http.StatusOK, summary)
}

func (h *handler) newRun(w http.ResponseWriter, r *http.Request, c caller) {
	var in report.Scope
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		h.refuse(w, "invalid JSON")
		return
	}
	s, ok := h.scope(w, r, c, in)
	if !ok {
		return
	}
	if s.Client != "" && !h.exists(r, s.Operator, s.Client) {
		h.refuse(w, unknownClient)
		return
	}
	run, err := h.journal.NewRun(r.Context(), s)
	if err != nil {
		h.internal(w, err)
		return
	}
	reply(w, http.StatusCreated, run)
}

func (h *handler) runs(w http.ResponseWriter, r *http.Request, c caller) {
	s, ok := h.scope(w, r, c, queryScope(r))
	if !ok {
		return
	}
	runs, err := h.journal.Runs(r.Context(), s)
	if err != nil {
		h.internal(w, err)
		return
	}
	reply(w, http.StatusOK, runs)
}
