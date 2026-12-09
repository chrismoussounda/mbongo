package pawapay

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

type failureReason struct {
	FailureCode    string `json:"failureCode"`
	FailureMessage string `json:"failureMessage"`
}

// ref is the id an answer is about, under the name its kind of payment gives it.
type ref struct{ key, id string }

// answer is pawaPay's envelope for initiations, refusals and errors; fields it leaves out stay empty.
type answer struct {
	ID            *ref
	Status        string
	Created       string
	NextStep      string
	FailureReason *failureReason
}

func (a answer) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	field := func(k string, v any) {
		if b.Len() > 1 {
			b.WriteByte(',')
		}
		kj, _ := json.Marshal(k)
		vj, _ := json.Marshal(v)
		b.Write(kj)
		b.WriteByte(':')
		b.Write(vj)
	}
	if a.ID != nil {
		field(a.ID.key, a.ID.id)
	}
	for _, f := range []struct{ k, v string }{{"status", a.Status}, {"created", a.Created}, {"nextStep", a.NextStep}} {
		if f.v != "" {
			field(f.k, f.v)
		}
	}
	if a.FailureReason != nil {
		field("failureReason", a.FailureReason)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func idOf(id string) *ref { return &ref{"depositId", id} }

// reject is a refusal with REJECTED: HTTP 200 for a refused payment, 400 for a bad request.
func reject(w http.ResponseWriter, httpStatus int, id *ref, code, message string) {
	writeJSON(w, httpStatus, answer{ID: id, Status: "REJECTED",
		FailureReason: &failureReason{code, message}})
}

const (
	messageUnknown  = "Unable to process request due to an unknown problem."
	messageBadToken = "The API token in the request is invalid."
	messageBadJSON  = "We are unable to parse the body of the request. Please consult API documentation for valid request payload."
)

func invalidMessage(param string) string {
	return "Value for parameter '" + param + "' is invalid. Please consult API documentation for validation rules."
}

func missingMessage(param string) string {
	return "Request does not include the required parameter '" + param + "'."
}

func invalid(w http.ResponseWriter, id *ref, param string) {
	reject(w, http.StatusBadRequest, id, "INVALID_PARAMETER", invalidMessage(param))
}

func missing(w http.ResponseWriter, id *ref, param string) {
	reject(w, http.StatusBadRequest, id, "MISSING_PARAMETER", missingMessage(param))
}

func (s *Service) internal(w http.ResponseWriter, r *http.Request, err error) {
	s.logger.Error("pawapay", "err", err)
	answers{kindOfPath(r.URL.Path)}.Internal(w)
}

// answers are pawaPay's replies to the faults Mbongo fakes. pawaPay documents no body for 429 and
// 503, so those carry its UNKNOWN_ERROR shape.
type answers struct{ kind kind }

func unknown(w http.ResponseWriter, httpStatus int, k kind) {
	writeJSON(w, httpStatus, answer{ID: k.ref(newUUID()),
		FailureReason: &failureReason{"UNKNOWN_ERROR", messageUnknown}})
}

func (a answers) RateLimited(w http.ResponseWriter) { unknown(w, http.StatusTooManyRequests, a.kind) }
func (a answers) Maintenance(w http.ResponseWriter) {
	unknown(w, http.StatusServiceUnavailable, a.kind)
}
func (a answers) Internal(w http.ResponseWriter) { unknown(w, http.StatusInternalServerError, a.kind) }
func (answers) TokenRevoked(w http.ResponseWriter) {
	unauthenticated(w, nil, "AUTHENTICATION_ERROR", messageBadToken)
}

// TokenRevokedTo answers exactly as a revoked token does: the request's depositId, REJECTED on a new deposit.
func (answers) TokenRevokedTo(w http.ResponseWriter, r *http.Request) {
	unauthenticated(w, r, "AUTHENTICATION_ERROR", messageBadToken)
}

// unauthenticated answers as the sandbox does: 401 with the payment's id (from the path or the
// body, a new one when there is none), and REJECTED on a new payment.
func unauthenticated(w http.ResponseWriter, r *http.Request, code, message string) {
	a := answer{ID: idOf(newUUID()), FailureReason: &failureReason{code, message}}
	if r == nil {
		writeJSON(w, http.StatusUnauthorized, a)
		return
	}
	k := kindOfPath(r.URL.Path)
	a.ID.key = k.idKey
	if id := r.PathValue("id"); id != "" {
		a.ID.id = id
	}
	if r.Method == http.MethodPost && r.URL.Path == "/v2/"+k.plural {
		a.Status = "REJECTED"
		raw, _ := io.ReadAll(io.LimitReader(r.Body, maxBody))
		var in map[string]any
		if json.Unmarshal(raw, &in) == nil {
			if id, ok := in[k.idKey].(string); ok && id != "" {
				a.ID.id = id
			}
		}
	}
	writeJSON(w, http.StatusUnauthorized, a)
}

func bearer(r *http.Request) (string, bool) {
	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return strings.TrimSpace(token), found && strings.TrimSpace(token) != ""
}

func (s *Service) caller(r *http.Request, _ []byte) string {
	token, _ := bearer(r)
	a, err := s.store.accountByToken(r.Context(), token)
	if err != nil {
		return ""
	}
	return a.ID
}

// authorized checks the API token: none is NO_AUTHENTICATION, a wrong or revoked one AUTHENTICATION_ERROR.
func (s *Service) authorized(next func(http.ResponseWriter, *http.Request, Account)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, found := bearer(r)
		if !found {
			unauthenticated(w, r, "NO_AUTHENTICATION",
				"API token not found in request. Please consult API documentation on how to obtain and include API token into requests.")
			return
		}
		a, err := s.store.accountByToken(r.Context(), token)
		if err != nil && !errors.Is(err, ErrNotFound) {
			s.internal(w, r, err)
			return
		}
		if err != nil || a.Off || subtle.ConstantTimeCompare([]byte(a.Token), []byte(token)) != 1 {
			unauthenticated(w, r, "AUTHENTICATION_ERROR", messageBadToken)
			return
		}
		if s.books.Clock().Now().Sub(a.LastUsed) >= time.Hour {
			if err := s.store.touch(r.Context(), a.ID); err != nil {
				s.logger.Error("pawapay last use", "err", err)
			}
		}
		next(w, r, a)
	})
}
