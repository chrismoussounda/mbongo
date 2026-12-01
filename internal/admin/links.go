package admin

import (
	"errors"
	"net/http"
	"time"

	"github.com/chrismoussounda/mbongo/internal/bank"
	"github.com/chrismoussounda/mbongo/internal/phone"
	"github.com/chrismoussounda/mbongo/internal/ui"
)

func (h *handler) phoneLink(w http.ResponseWriter, r *http.Request, c caller) {
	var in struct {
		Operator string `json:"operator"`
		Number   string `json:"number"`
		Origin   string `json:"origin"`
	}
	if !read(w, r, &in) {
		return
	}
	var workspace int64
	if !c.admin {
		id, ok := h.owners.Workspace(r.Context(), c.token)
		if !ok {
			unauthorized(w)
			return
		}
		workspace = id
	}
	path, l, err := h.devices.NewLink(r.Context(), phone.Link{Workspace: workspace,
		Operator: bank.Operator(in.Operator), Number: in.Number, Origin: in.Origin})
	var bad phone.InvalidLink
	switch {
	case errors.As(err, &bad):
		h.refuse(w, string(bad))
		return
	case err != nil:
		h.internal(w, err)
		return
	}
	reply(w, http.StatusCreated, map[string]string{"url": ui.BaseURL(r) + path, "origin": l.Origin,
		"expiresAt": l.ExpiresAt.Format(time.RFC3339)})
}
