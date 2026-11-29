package admin

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/chrismoussounda/mbongo/internal/faults"
)

func (h *handler) addRule(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Operator     string  `json:"operator"`
		Client       string  `json:"client"`
		Operation    string  `json:"operation"`
		Phone        string  `json:"phone"`
		Fault        string  `json:"fault"`
		Times        *int    `json:"times"`
		DelaySeconds float64 `json:"delaySeconds"`
	}
	if !read(w, r, &in) {
		return
	}
	if in.Client != "" && !h.exists(r, in.Operator, in.Client) {
		h.refuse(w, "unknown client: an MTN API user or an Airtel client id")
		return
	}
	rule := faults.Rule{Operator: in.Operator, Client: in.Client, Operation: in.Operation, Phone: in.Phone,
		Fault: in.Fault, Times: 1, Delay: time.Duration(in.DelaySeconds * float64(time.Second))}
	if in.Times != nil {
		rule.Times = *in.Times
	}
	rule, err := h.faults.Add(r.Context(), rule)
	if bad := (faults.Invalid{}); errors.As(err, &bad) {
		h.refuse(w, bad.Reason)
		return
	}
	if err != nil {
		h.internal(w, err)
		return
	}
	reply(w, http.StatusCreated, rule)
}

func (h *handler) exists(r *http.Request, operator, client string) bool {
	switch operator {
	case "mtn":
		_, err := h.mtn.SubscriptionOf(r.Context(), client)
		return err == nil
	case "airtel":
		_, err := h.airtel.App(r.Context(), client)
		return err == nil
	}
	return false
}

func (h *handler) listRules(w http.ResponseWriter, r *http.Request) {
	rules, err := h.faults.List(r.Context())
	if err != nil {
		h.internal(w, err)
		return
	}
	reply(w, http.StatusOK, rules)
}

func (h *handler) removeRule(w http.ResponseWriter, r *http.Request) {
	var id int64
	if raw := r.PathValue("id"); raw != "" {
		var err error
		if id, err = strconv.ParseInt(raw, 10, 64); err != nil || id <= 0 {
			h.refuse(w, "id must be a rule's id")
			return
		}
	}
	err := h.faults.Remove(r.Context(), id)
	if errors.Is(err, faults.ErrNotFound) {
		reply(w, http.StatusNotFound, map[string]string{"error": "no such rule"})
		return
	}
	if err != nil {
		h.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
