package admin

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/chrismoussounda/mbongo/internal/pawapay"
)

// PawapayRoutes are the admin routes of Mbongo's pawaPay: they all need the admin token, as
// workspaces do not hold pawaPay accounts yet. Without a token they are off.
func PawapayRoutes(mux *http.ServeMux, token string, p *pawapay.Service, logger *slog.Logger) {
	if token == "" {
		return
	}
	h := &pawapayHandler{handler: &handler{token: token, logger: logger}, pawapay: p}
	mux.HandleFunc("POST /_mbongo/pawapay/accounts", h.guard(h.create))
	mux.HandleFunc("PATCH /_mbongo/pawapay/accounts/{account}", h.guard(h.settings))
	mux.HandleFunc("POST /_mbongo/pawapay/{account}/deposits/{id}/approve", h.guard(h.decide(true)))
	mux.HandleFunc("POST /_mbongo/pawapay/{account}/deposits/{id}/refuse", h.guard(h.decide(false)))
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
