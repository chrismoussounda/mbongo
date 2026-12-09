// Package admin is Mbongo's own API, for what an operator does by hand: issuing keys,
// opening wallets, and the payer's yes or no for tests that skip the phone page.
package admin

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/chrismoussounda/mbongo/internal/airtel"
	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/faults"
	"github.com/chrismoussounda/mbongo/internal/money"
	"github.com/chrismoussounda/mbongo/internal/mtn"
	"github.com/chrismoussounda/mbongo/internal/pawapay"
	"github.com/chrismoussounda/mbongo/internal/phone"
	"github.com/chrismoussounda/mbongo/internal/report"
)

// Devices opens a new customer with the SIM in the phone of another number, and lets a number's
// prompts show inside another site.
type Devices interface {
	OpenInPhoneOf(ctx context.Context, op bank.Operator, newNumber, currency string, balance int64,
		number string) (bank.Account, error)
	NewLink(ctx context.Context, l phone.Link) (string, phone.Link, error)
}

// Owners lets a workspace token act on its own clients, on the public demo.
type Owners interface {
	Owns(ctx context.Context, token, operator, client string) bool
	Known(ctx context.Context, token string) bool
	Workspace(ctx context.Context, token string) (int64, bool)
}

type handler struct {
	token   string
	owners  Owners
	devices Devices
	books   *bank.Bank
	mtn     *mtn.Service
	airtel  *airtel.Service
	pawapay *pawapay.Service
	faults  *faults.Injector
	journal *report.Recorder
	logger  *slog.Logger
}

// Routes does nothing without a token or owners, so the admin API is off unless asked for; the
// routes that make clients and customers need the admin token itself. owners may be nil.
func Routes(mux *http.ServeMux, token string, owners Owners, books *bank.Bank, m *mtn.Service, a *airtel.Service,
	p *pawapay.Service, f *faults.Injector, d Devices, journal *report.Recorder, logger *slog.Logger) {
	if token == "" && owners == nil {
		return
	}
	h := &handler{token: token, owners: owners, books: books, mtn: m, airtel: a, pawapay: p, faults: f, devices: d, journal: journal, logger: logger}
	if token != "" {
		mux.HandleFunc("POST /_mbongo/mtn/subscriptions", h.guard(h.subscription))
		mux.HandleFunc("POST /_mbongo/mtn/api-users", h.guard(h.apiUser))
		mux.HandleFunc("POST /_mbongo/customers", h.guard(h.customer))
		mux.HandleFunc("POST /_mbongo/airtel/apps", h.guard(h.airtelApp))
	}
	mux.HandleFunc("POST /_mbongo/mtn/{user}/fund", h.owner("mtn", "user", h.fund))
	mux.HandleFunc("POST /_mbongo/mtn/{user}/requests/{ref}/approve", h.owner("mtn", "user", h.decide(true)))
	mux.HandleFunc("POST /_mbongo/mtn/{user}/requests/{ref}/refuse", h.owner("mtn", "user", h.decide(false)))
	mux.HandleFunc("POST /_mbongo/rules", h.scoped(h.addRule))
	mux.HandleFunc("GET /_mbongo/rules", h.scoped(h.listRules))
	mux.HandleFunc("DELETE /_mbongo/rules", h.scoped(h.removeRule))
	mux.HandleFunc("DELETE /_mbongo/rules/{id}", h.scoped(h.removeRule))
	mux.HandleFunc("POST /_mbongo/airtel/{client}/fund", h.owner("airtel", "client", h.airtelFund))
	mux.HandleFunc("POST /_mbongo/airtel/{client}/payments/{id}/approve", h.owner("airtel", "client", h.airtelDecide(true)))
	mux.HandleFunc("POST /_mbongo/airtel/{client}/payments/{id}/refuse", h.owner("airtel", "client", h.airtelDecide(false)))
	mux.HandleFunc("POST /_mbongo/phone-links", h.scoped(h.phoneLink))
	mux.HandleFunc("GET /_mbongo/report", h.scoped(h.report))
	mux.HandleFunc("GET /_mbongo/report/runs", h.scoped(h.runs))
	mux.HandleFunc("POST /_mbongo/report/runs", h.scoped(h.newRun))
	if p != nil {
		pawapayRoutes(mux, h)
	}
}

func (h *handler) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.admin(bearer(r)) {
			reply(w, http.StatusUnauthorized, map[string]string{"error": "admin token required"})
			return
		}
		next(w, r)
	}
}

// owner also lets in the workspace token of the client named by the path; another client's
// answers as a wrong token does, so it tells nothing about who exists.
func (h *handler) owner(operator, key string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := bearer(r)
		if !h.admin(got) && (h.owners == nil || got == "" || !h.owners.Owns(r.Context(), got, operator, r.PathValue(key))) {
			reply(w, http.StatusUnauthorized, map[string]string{"error": "admin or workspace token required"})
			return
		}
		next(w, r)
	}
}

type caller struct {
	admin bool
	token string
}

func (c caller) owns(h *handler, r *http.Request, operator, client string) bool {
	return c.admin || (client != "" && h.owners.Owns(r.Context(), c.token, operator, client))
}

// scoped also lets in a workspace token: each handler keeps it to its own clients.
func (h *handler) scoped(next func(http.ResponseWriter, *http.Request, caller)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := bearer(r)
		if h.admin(got) {
			next(w, r, caller{admin: true})
			return
		}
		if h.owners == nil || got == "" || !h.owners.Known(r.Context(), got) {
			unauthorized(w)
			return
		}
		next(w, r, caller{token: got})
	}
}

func unauthorized(w http.ResponseWriter) {
	reply(w, http.StatusUnauthorized, map[string]string{"error": "admin or workspace token required"})
}

func (h *handler) admin(token string) bool {
	return token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(h.token)) == 1
}

func bearer(r *http.Request) string {
	if got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return got
	}
	return ""
}

func (h *handler) subscription(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Product string `json:"product"`
		Partner string `json:"partner"`
	}
	if !read(w, r, &in) {
		return
	}
	key, err := h.mtn.CreateSubscription(r.Context(), in.Product, in.Partner)
	if errors.Is(err, mtn.ErrUnknownProduct) {
		h.refuse(w, "product must be collection or disbursement")
		return
	}
	if err != nil {
		h.internal(w, err)
		return
	}
	reply(w, http.StatusCreated, map[string]string{"subscriptionKey": key})
}

func (h *handler) apiUser(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SubscriptionKey      string `json:"subscriptionKey"`
		ProviderCallbackHost string `json:"providerCallbackHost"`
		TargetEnvironment    string `json:"targetEnvironment"`
		AutoApprove          bool   `json:"autoApprove"`
	}
	if !read(w, r, &in) {
		return
	}
	id, key, err := h.mtn.CreateAPIUser(r.Context(), in.SubscriptionKey, in.ProviderCallbackHost, in.TargetEnvironment)
	switch {
	case errors.Is(err, mtn.ErrUnknownSubscription):
		h.refuse(w, "unknown subscriptionKey")
		return
	case errors.Is(err, mtn.ErrUnknownEnvironment):
		h.refuse(w, "targetEnvironment must be sandbox or mtncongo")
		return
	case err != nil:
		h.internal(w, err)
		return
	}
	if in.AutoApprove {
		if err := h.mtn.SetAutoApprove(r.Context(), id, true); err != nil {
			h.internal(w, err)
			return
		}
	}
	reply(w, http.StatusCreated, map[string]string{"apiUser": id, "apiKey": key})
}

func (h *handler) customer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Operator string `json:"operator"`
		Phone    string `json:"phone"`
		Currency string `json:"currency"`
		Balance  string `json:"balance"`
		// SameDeviceAs is another customer's number: the new SIM goes into that number's phone.
		SameDeviceAs string `json:"sameDeviceAs"`
	}
	if !read(w, r, &in) {
		return
	}
	if in.Operator != string(bank.MTN) && in.Operator != string(bank.Airtel) {
		h.refuse(w, "operator must be mtn or airtel")
		return
	}
	balance := int64(0)
	if in.Balance != "" {
		var err error
		if balance, err = money.Parse(in.Balance, in.Currency); err != nil {
			h.refuse(w, "balance must be an amount in "+in.Currency+", such as 5000 or 50.00")
			return
		}
	}
	op := bank.Operator(in.Operator)
	var a bank.Account
	var err error
	if in.SameDeviceAs != "" {
		a, err = h.devices.OpenInPhoneOf(r.Context(), op, in.Phone, in.Currency, balance, in.SameDeviceAs)
	} else {
		a, err = h.books.OpenCustomer(r.Context(), op, in.Phone, in.Currency, balance)
	}
	switch {
	case errors.Is(err, phone.ErrUnknownNumber):
		h.refuse(w, "sameDeviceAs must be the number of an existing customer")
		return
	case errors.Is(err, phone.ErrAmbiguous):
		h.refuse(w, "sameDeviceAs is a customer at both operators")
		return
	case errors.Is(err, phone.ErrFull):
		reply(w, http.StatusConflict, map[string]string{"error": "that phone already holds two SIMs"})
		return
	case errors.Is(err, bank.ErrExists):
		reply(w, http.StatusConflict, map[string]string{"error": "this customer already exists"})
		return
	case errors.Is(err, bank.ErrInvalid):
		h.refuse(w, "phone is required")
		return
	case errors.Is(err, bank.ErrCurrency):
		h.refuse(w, "currency must be XAF, XOF or EUR")
		return
	case err != nil:
		h.internal(w, err)
		return
	}
	out := map[string]string{"operator": in.Operator, "phone": a.Name, "currency": a.Currency}
	out["balance"], _ = money.Format(a.Balance, a.Currency)
	if in.SameDeviceAs != "" {
		out["sameDeviceAs"] = in.SameDeviceAs
	}
	reply(w, http.StatusCreated, out)
}

func (h *handler) fund(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Amount string `json:"amount"`
	}
	if !read(w, r, &in) {
		return
	}
	a, err := h.mtn.Account(r.Context(), r.PathValue("user"))
	if errors.Is(err, mtn.ErrNotFound) {
		reply(w, http.StatusNotFound, map[string]string{"error": "no such API user"})
		return
	}
	if err != nil {
		h.internal(w, err)
		return
	}
	amount, err := money.Parse(in.Amount, a.Currency)
	if err != nil || amount == 0 {
		h.refuse(w, "amount must be a positive amount in "+a.Currency)
		return
	}
	if a, err = h.mtn.Fund(r.Context(), r.PathValue("user"), amount); err != nil {
		h.internal(w, err)
		return
	}
	balance, _ := money.Format(a.Balance, a.Currency)
	reply(w, http.StatusOK, map[string]string{"balance": balance, "currency": a.Currency})
}

func (h *handler) decide(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ref := r.PathValue("user"), r.PathValue("ref")
		var err error
		if approve {
			err = h.mtn.Approve(r.Context(), user, ref)
		} else {
			err = h.mtn.Refuse(r.Context(), user, ref)
		}
		switch {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, mtn.ErrNotFound):
			reply(w, http.StatusNotFound, map[string]string{"error": "no such request"})
		case errors.Is(err, bank.ErrDecided):
			reply(w, http.StatusConflict, map[string]string{"error": "already decided"})
		default:
			h.internal(w, err)
		}
	}
}

func (h *handler) refuse(w http.ResponseWriter, message string) {
	reply(w, http.StatusBadRequest, map[string]string{"error": message})
}

func (h *handler) internal(w http.ResponseWriter, err error) {
	h.logger.Error("admin", "err", err)
	reply(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
}

func read(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(into); err != nil {
		reply(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return false
	}
	return true
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
