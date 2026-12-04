package mtn

import (
	"encoding/base64"
	"net/http"
	"regexp"
	"strings"
)

func (s *Service) issueToken(product string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Ocp-Apim-Subscription-Key")
		if p, err := s.store.subscriptionProduct(r.Context(), key); err != nil || p != product {
			apimDenied(w, r)
			return
		}
		if _, sent := r.Header["Authorization"]; !sent {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		id, secret, ok := basicAuth(r)
		scheme, creds, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if strings.EqualFold(scheme, "Basic") && !ok && !isBase64(creds) {
			// The firewall in front of MTN's API stops credentials that aren't base64.
			gatewayRejected(w)
			return
		}
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// MTN's sandbox refuses a well-formed login with 401 and fails one it can't even look up with 500.
		if !isUUID(strings.ToLower(id)) || !apiKeyShape.MatchString(secret) {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "login_failed"})
			return
		}
		u, err := s.store.apiUser(r.Context(), id)
		if err != nil || u.Off || u.Subscription != key || u.APIKey == "" || u.APIKey != secret {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
			return
		}
		token, err := s.store.addToken(r.Context(), u.ID, product, s.books.Clock().Now().Add(tokenTTL))
		if err != nil {
			s.internal(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token": token, "token_type": "access_token", "expires_in": int(tokenTTL.Seconds()),
		})
	}
}

func (s *Service) caller(r *http.Request, _ []byte) string {
	switch {
	case strings.HasSuffix(r.URL.Path, "/token/"):
		id, _, _ := basicAuth(r)
		return id
	case strings.HasPrefix(r.URL.Path, "/v1_0/apiuser"):
		if id := r.PathValue("id"); id != "" {
			return id
		}
		return r.Header.Get("X-Reference-Id")
	}
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	user, _, _, err := s.store.token(r.Context(), token)
	if err != nil {
		return ""
	}
	return user
}

func (s *Service) authorized(product string, next func(http.ResponseWriter, *http.Request, apiUser)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Ocp-Apim-Subscription-Key")
		if p, err := s.store.subscriptionProduct(r.Context(), key); err != nil || p != product {
			apimDenied(w, r)
			return
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if _, sent := r.Header["Authorization"]; sent && (!ok || token == "") {
			// MTN's sandbox refuses a header that can't hold a token, unlike one left out or a token it doesn't know.
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		user, tokenProduct, expires, err := s.store.token(r.Context(), token)
		if err != nil || tokenProduct != product || !s.books.Clock().Now().Before(expires) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		u, err := s.store.apiUser(r.Context(), user)
		if err != nil {
			s.internal(w, err)
			return
		}
		if u.Off {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if u.Subscription != key {
			apimDenied(w, r)
			return
		}
		if env := r.Header.Get("X-Target-Environment"); env != u.Environment {
			_, named := r.Header["X-Target-Environment"]
			switch {
			// MTN's sandbox refuses a header sent empty on every call, unlike one left out.
			case named && env == "":
				w.WriteHeader(http.StatusBadRequest)
			// MTN's sandbox refuses a name that is none of MTN's environments before looking anything up.
			case env != "" && !mtnEnvironments[env]:
				w.WriteHeader(http.StatusBadRequest)
			// MTN's sandbox reads the reference before the environment.
			case r.Method == http.MethodGet && r.PathValue("ref") != "" && !isUUID(r.PathValue("ref")):
				w.WriteHeader(http.StatusBadRequest)
			// MTN looks a payment up within the environment named, so from elsewhere it isn't there.
			case r.Method == http.MethodGet && r.PathValue("ref") != "":
				notFound(w)
			// MTN's sandbox fails a balance call that names no environment instead of refusing it.
			case env == "" && strings.HasSuffix(r.URL.Path, "/account/balance"):
				w.WriteHeader(http.StatusInternalServerError)
			case env == "":
				w.WriteHeader(http.StatusBadRequest)
			default:
				wrongEnvironment(w)
			}
			return
		}
		next(w, r, u)
	}
}

// apiKeyShape is the only key MTN's sandbox looks up; any other one fails the login before the check.
var apiKeyShape = regexp.MustCompile(`^[a-z0-9]{32}$`)

func isBase64(s string) bool {
	_, err := decodeBase64(s)
	return err == nil
}

// decodeBase64 also takes base64 without its = padding, as MTN's sandbox does.
func decodeBase64(s string) ([]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

func basicAuth(r *http.Request) (id, secret string, ok bool) {
	if id, secret, ok = r.BasicAuth(); ok {
		return id, secret, true
	}
	scheme, creds, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Basic") {
		return "", "", false
	}
	b, err := decodeBase64(creds)
	if err != nil {
		return "", "", false
	}
	return strings.Cut(string(b), ":")
}

// mtnEnvironments are the X-Target-Environment values MTN's docs list.
var mtnEnvironments = map[string]bool{Sandbox: true, MTNCongo: true, "mtnuganda": true, "mtnghana": true,
	"mtnivorycoast": true, "mtnzambia": true, "mtncameroon": true, "mtnbenin": true, "mtnswaziland": true,
	"mtnguineaconakry": true, "mtnsouthafrica": true, "mtnliberia": true}

// apimDenied copies the gateway's answer to a missing or wrong subscription key.
func apimDenied(w http.ResponseWriter, r *http.Request) {
	message := "Access denied due to invalid subscription key. Make sure to provide a valid key for an active subscription."
	if _, sent := r.Header["Ocp-Apim-Subscription-Key"]; !sent {
		message = "Access denied due to missing subscription key. Make sure to include subscription key when making requests to an API."
	}
	writeJSON(w, http.StatusUnauthorized, map[string]any{"statusCode": 401, "message": message})
}

// gatewayNotFound copies the gateway's answer to a path or method MTN's API doesn't have.
func gatewayNotFound(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusNotFound, map[string]any{"statusCode": 404, "message": "Resource not found"})
}

func notFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "RESOURCE_NOT_FOUND", "Requested resource was not found.")
}

func wrongEnvironment(w http.ResponseWriter) {
	writeError(w, http.StatusInternalServerError, "NOT_ALLOWED_TARGET_ENVIRONMENT", "Access to target environment is forbidden.")
}
