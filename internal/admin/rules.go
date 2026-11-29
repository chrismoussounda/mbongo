package admin

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/chrismoussounda/mbongo/internal/faults"
)

// caller is who asks for a rules call: the admin, or the holder of a workspace token.
type caller struct {
	admin bool
	token string
}

func (c caller) owns(h *handler, r *http.Request, operator, client string) bool {
	return c.admin || (client != "" && h.owners.Owns(r.Context(), c.token, operator, client))
}

// rules lets in the admin, and a workspace token for the rules of its own clients.
func (h *handler) rules(next func(http.ResponseWriter, *http.Request, caller)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := bearer(r)
		if h.admin(got) {
			next(w, r, caller{admin: true})
			return
		}
		if h.owners == nil || got == "" || !h.owners.Known(r.Context(), got) {
			reply(w, http.StatusUnauthorized, map[string]string{"error": "admin or workspace token required"})
			return
		}
		next(w, r, caller{token: got})
	}
}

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
		reply(w, http.StatusUnauthorized, map[string]string{"error": "admin or workspace token required"})
		return
	case in.Client != "" && !h.exists(r, in.Operator, in.Client):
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
