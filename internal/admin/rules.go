package admin

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/chrismoussounda/mbongo/internal/faults"
)

func (h *handler) addRule(w http.ResponseWriter, r *http.Request, c caller) {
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
	switch {
	case !c.admin && in.Client == "":
		h.refuse(w, "a workspace token's rules name one of its clients")
		return
	case !c.owns(h, r, in.Operator, in.Client):
		unauthorized(w)
		return
	case in.Client != "" && !h.exists(r, in.Operator, in.Client):
		h.refuse(w, unknownClient)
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

const unknownClient = "unknown client: an MTN API user, an Airtel client id or a pawaPay account id"

func (h *handler) exists(r *http.Request, operator, client string) bool {
	switch operator {
	case "mtn":
		_, err := h.mtn.SubscriptionOf(r.Context(), client)
		return err == nil
	case "airtel":
		_, err := h.airtel.App(r.Context(), client)
		return err == nil
	case "pawapay":
		if h.pawapay == nil {
			return false
		}
		_, err := h.pawapay.Account(r.Context(), client)
		return err == nil
	}
	return false
}

func (h *handler) ownRules(r *http.Request, c caller) ([]faults.Rule, error) {
	rules, err := h.faults.List(r.Context())
	if err != nil || c.admin {
		return rules, err
	}
	own := []faults.Rule{}
	for _, rule := range rules {
		if c.owns(h, r, rule.Operator, rule.Client) {
			own = append(own, rule)
		}
	}
	return own, nil
}

func (h *handler) listRules(w http.ResponseWriter, r *http.Request, c caller) {
	rules, err := h.ownRules(r, c)
	if err != nil {
		h.internal(w, err)
		return
	}
	reply(w, http.StatusOK, rules)
}

// Another workspace's rule answers as a missing one does.
func (h *handler) removeRule(w http.ResponseWriter, r *http.Request, c caller) {
	raw := r.PathValue("id")
	if raw == "" {
		h.removeAll(w, r, c)
		return
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		h.refuse(w, "id must be a rule's id")
		return
	}
	if !c.admin {
		rule, err := h.faults.Get(r.Context(), id)
		if err == nil && !c.owns(h, r, rule.Operator, rule.Client) {
			err = faults.ErrNotFound
		}
		if err != nil {
			h.ruleError(w, err)
			return
		}
	}
	if err := h.faults.Remove(r.Context(), id); err != nil {
		h.ruleError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) removeAll(w http.ResponseWriter, r *http.Request, c caller) {
	if c.admin {
		if err := h.faults.Remove(r.Context(), 0); err != nil {
			h.internal(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	rules, err := h.ownRules(r, c)
	if err != nil {
		h.internal(w, err)
		return
	}
	for _, rule := range rules {
		if err := h.faults.Remove(r.Context(), rule.ID); err != nil && !errors.Is(err, faults.ErrNotFound) {
			h.internal(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) ruleError(w http.ResponseWriter, err error) {
	if errors.Is(err, faults.ErrNotFound) {
		reply(w, http.StatusNotFound, map[string]string{"error": "no such rule"})
		return
	}
	h.internal(w, err)
}
