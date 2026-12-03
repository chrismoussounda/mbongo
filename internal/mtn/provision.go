package mtn

import (
	"errors"
	"net/http"
)

func (s *Service) createAPIUser(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Ocp-Apim-Subscription-Key")
	if _, err := s.store.subscriptionProduct(r.Context(), key); err != nil {
		apimDenied(w, r)
		return
	}
	id := r.Header.Get("X-Reference-Id")
	if _, sent := r.Header["X-Reference-Id"]; !sent {
		// MTN's sandbox fails without one instead of refusing, unlike one sent empty.
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if !isUUID(id) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var body struct {
		ProviderCallbackHost text `json:"providerCallbackHost"`
	}
	if !readBody(w, r, &body) {
		return
	}
	if body.ProviderCallbackHost == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if _, err := s.store.apiUser(r.Context(), id); err == nil {
		writeError(w, http.StatusConflict, "RESOURCE_ALREADY_EXIST", "Duplicated reference id. Creation of resource failed.")
		return
	}
	if s.newUser != nil {
		done, err := s.newUser(r, key)
		if err != nil {
			writeError(w, http.StatusForbidden, "RESOURCE_LIMIT_REACHED", err.Error())
			return
		}
		defer done()
	}
	if err := s.store.addAPIUser(r.Context(), apiUser{ID: id, Subscription: key,
		CallbackHost: string(body.ProviderCallbackHost), Environment: Sandbox}); err != nil {
		s.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (s *Service) sandboxUser(w http.ResponseWriter, r *http.Request) (apiUser, bool) {
	key := r.Header.Get("Ocp-Apim-Subscription-Key")
	if _, err := s.store.subscriptionProduct(r.Context(), key); err != nil {
		apimDenied(w, r)
		return apiUser{}, false
	}
	if !isUUID(r.PathValue("id")) {
		w.WriteHeader(http.StatusBadRequest)
		return apiUser{}, false
	}
	u, err := s.store.apiUser(r.Context(), r.PathValue("id"))
	if errors.Is(err, ErrNotFound) || (err == nil && (u.Subscription != key || u.Environment != Sandbox)) {
		notFound(w)
		return apiUser{}, false
	}
	if err != nil {
		s.internal(w, err)
		return apiUser{}, false
	}
	return u, true
}

func (s *Service) getAPIUser(w http.ResponseWriter, r *http.Request) {
	u, ok := s.sandboxUser(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"providerCallbackHost": u.CallbackHost, "targetEnvironment": u.Environment})
}

func (s *Service) createAPIKey(w http.ResponseWriter, r *http.Request) {
	u, ok := s.sandboxUser(w, r)
	if !ok {
		return
	}
	key := randomHex()
	if err := s.store.setAPIKey(r.Context(), u.ID, key); err != nil {
		s.internal(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"apiKey": key})
}
