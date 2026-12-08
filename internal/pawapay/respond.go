package pawapay

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

type failureReason struct {
	FailureCode    string `json:"failureCode"`
	FailureMessage string `json:"failureMessage"`
}

// answer is pawaPay's envelope for initiations, refusals and errors; fields it leaves out stay empty.
type answer struct {
	DepositID     *string        `json:"depositId,omitempty"`
	Status        string         `json:"status,omitempty"`
	Created       string         `json:"created,omitempty"`
	NextStep      string         `json:"nextStep,omitempty"`
	FailureReason *failureReason `json:"failureReason,omitempty"`
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func idOf(id string) *string { return &id }

// reject is a refusal with REJECTED: HTTP 200 for a refused payment, 400 for a bad request.
func reject(w http.ResponseWriter, httpStatus int, depositID *string, code, message string) {
	writeJSON(w, httpStatus, answer{DepositID: depositID, Status: "REJECTED",
		FailureReason: &failureReason{code, message}})
}

const (
	messageUnknown  = "Unable to process request due to an unknown problem."
	messageBadToken = "The API token in the request is invalid."
	messageBadJSON  = "We are unable to parse the body of the request. Please consult API documentation for valid request payload."
)

func invalid(w http.ResponseWriter, depositID *string, param string) {
	reject(w, http.StatusBadRequest, depositID, "INVALID_PARAMETER",
		"Value for parameter '"+param+"' is invalid. Please consult API documentation for validation rules.")
}

func missing(w http.ResponseWriter, depositID *string, param string) {
	reject(w, http.StatusBadRequest, depositID, "MISSING_PARAMETER", "Request does not include the required parameter '"+param+"'.")
}

func (s *Service) internal(w http.ResponseWriter, err error) {
	s.logger.Error("pawapay", "err", err)
	answers{}.Internal(w)
}

// answers are pawaPay's replies to the faults Mbongo fakes. pawaPay documents no body for 429 and
// 503, so those carry its UNKNOWN_ERROR shape.
type answers struct{}

func unknown(w http.ResponseWriter, httpStatus int) {
	writeJSON(w, httpStatus, answer{DepositID: idOf(newUUID()),
		FailureReason: &failureReason{"UNKNOWN_ERROR", messageUnknown}})
}

func (answers) RateLimited(w http.ResponseWriter) { unknown(w, http.StatusTooManyRequests) }
func (answers) Maintenance(w http.ResponseWriter) { unknown(w, http.StatusServiceUnavailable) }
func (answers) Internal(w http.ResponseWriter)    { unknown(w, http.StatusInternalServerError) }
func (answers) TokenRevoked(w http.ResponseWriter) {
	unauthenticated(w, nil, "AUTHENTICATION_ERROR", messageBadToken)
}

// TokenRevokedTo answers exactly as a revoked token does: the request's depositId, REJECTED on a new deposit.
func (answers) TokenRevokedTo(w http.ResponseWriter, r *http.Request) {
	unauthenticated(w, r, "AUTHENTICATION_ERROR", messageBadToken)
}

// unauthenticated answers as the sandbox does: 401 with the deposit's id (from the path or the
// body, a new one when there is none), and REJECTED on a new deposit.
func unauthenticated(w http.ResponseWriter, r *http.Request, code, message string) {
	a := answer{DepositID: idOf(newUUID()), FailureReason: &failureReason{code, message}}
	if r == nil {
		writeJSON(w, http.StatusUnauthorized, a)
		return
	}
	if id := r.PathValue("id"); id != "" {
		a.DepositID = idOf(id)
	}
	if r.Method == http.MethodPost && r.URL.Path == "/v2/deposits" {
		a.Status = "REJECTED"
		raw, _ := io.ReadAll(io.LimitReader(r.Body, maxBody))
		var in struct {
			DepositID string `json:"depositId"`
		}
		if json.Unmarshal(raw, &in) == nil && in.DepositID != "" {
			a.DepositID = idOf(in.DepositID)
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
			s.internal(w, err)
			return
		}
		if err != nil || a.Off || subtle.ConstantTimeCompare([]byte(a.Token), []byte(token)) != 1 {
			unauthenticated(w, r, "AUTHENTICATION_ERROR", messageBadToken)
			return
		}
		next(w, r, a)
	})
}
