package admin

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/chrismoussounda/mbongo/internal/money"
	"github.com/chrismoussounda/mbongo/internal/pawapay"
)

// PawapayRoutes are the admin routes of Mbongo's pawaPay, off as Routes are. Making an account or
// changing its settings needs the admin token; a workspace token can fund its own accounts and
// answer their deposits. owners may be nil.
func PawapayRoutes(mux *http.ServeMux, token string, owners Owners, p *pawapay.Service, logger *slog.Logger) {
	if token == "" && owners == nil {
		return
	}
	h := &pawapayHandler{handler: &handler{token: token, owners: owners, logger: logger}, pawapay: p}
	if token != "" {
		mux.HandleFunc("POST /_mbongo/pawapay/accounts", h.guard(h.create))
		mux.HandleFunc("PATCH /_mbongo/pawapay/accounts/{account}", h.guard(h.settings))
	}
	mux.HandleFunc("POST /_mbongo/pawapay/{account}/fund", h.owner("pawapay", "account", h.fund))
	mux.HandleFunc("POST /_mbongo/pawapay/{account}/deposits/{id}/approve", h.owner("pawapay", "account", h.decide(true)))
	mux.HandleFunc("POST /_mbongo/pawapay/{account}/deposits/{id}/refuse", h.owner("pawapay", "account", h.decide(false)))
}

type pawapayHandler struct {
	*handler
	pawapay *pawapay.Service
}

func (h *pawapayHandler) create(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name            string `json:"name"`
		CallbackURL     string `json:"callbackUrl"`
		SignedCallbacks bool   `json:"signedCallbacks"`
		AutoApprove     bool   `json:"autoApprove"`
	}
	if !read(w, r, &in) {
		return
	}
	if in.Name == "" {
		h.refuse(w, "name is required")
		return
	}
	a, err := h.pawapay.CreateAccount(r.Context(), pawapay.Account{Name: in.Name, CallbackURL: in.CallbackURL,
		SignedCallbacks: in.SignedCallbacks, AutoApprove: in.AutoApprove})
	if err != nil {
		h.internal(w, err)
		return
	}
	reply(w, http.StatusCreated, pawapayAccount(a))
}

// settings changes what the request names and leaves the rest.
func (h *pawapayHandler) settings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SignedCallbacks *bool `json:"signedCallbacks"`
		AutoApprove     *bool `json:"autoApprove"`
		Off             *bool `json:"off"`
	}
	if !read(w, r, &in) {
		return
	}
	ctx, id := r.Context(), r.PathValue("account")
	var err error
	if _, err = h.pawapay.Account(ctx, id); err == nil && in.SignedCallbacks != nil {
		err = h.pawapay.SetSignedCallbacks(ctx, id, *in.SignedCallbacks)
	}
	if err == nil && in.AutoApprove != nil {
		err = h.pawapay.SetAutoApprove(ctx, id, *in.AutoApprove)
	}
	if err == nil && in.Off != nil {
		err = h.pawapay.SetOff(ctx, id, *in.Off)
	}
	var a pawapay.Account
	if err == nil {
		a, err = h.pawapay.Account(ctx, id)
	}
	switch {
	case errors.Is(err, pawapay.ErrNotFound):
		reply(w, http.StatusNotFound, map[string]string{"error": "no such account"})
	case err != nil:
		h.internal(w, err)
	default:
		reply(w, http.StatusOK, pawapayAccount(a))
	}
}

func (h *pawapayHandler) fund(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider string `json:"provider"`
		Amount   string `json:"amount"`
	}
	if !read(w, r, &in) {
		return
	}
	amount, err := money.Parse(in.Amount, "XAF")
	if err != nil || amount == 0 {
		h.refuse(w, "amount must be a positive amount in XAF")
		return
	}
	a, err := h.pawapay.Fund(r.Context(), r.PathValue("account"), in.Provider, amount)
	switch {
	case errors.Is(err, pawapay.ErrNoProvider):
		h.refuse(w, err.Error())
	case errors.Is(err, pawapay.ErrNotFound):
		reply(w, http.StatusNotFound, map[string]string{"error": "no such account"})
	case err != nil:
		h.internal(w, err)
	default:
		balance, _ := money.Format(a.Balance, a.Currency)
		reply(w, http.StatusOK, map[string]string{"provider": in.Provider, "balance": balance, "currency": a.Currency})
	}
}

func pawapayAccount(a pawapay.Account) map[string]any {
	return map[string]any{"id": a.ID, "token": a.Token, "name": a.Name, "callbackUrl": a.CallbackURL,
		"signedCallbacks": a.SignedCallbacks, "autoApprove": a.AutoApprove, "off": a.Off}
}

func (h *pawapayHandler) decide(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account, id := r.PathValue("account"), r.PathValue("id")
		var err error
		if approve {
			err = h.pawapay.Approve(r.Context(), account, id)
		} else {
			err = h.pawapay.Refuse(r.Context(), account, id)
		}
		switch {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, pawapay.ErrNotFound):
			reply(w, http.StatusNotFound, map[string]string{"error": "no such deposit"})
		case errors.Is(err, pawapay.ErrDecided):
			reply(w, http.StatusConflict, map[string]string{"error": "already decided"})
		default:
			h.internal(w, err)
		}
	}
}
