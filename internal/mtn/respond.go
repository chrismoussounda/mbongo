package mtn

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
)

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"code": code, "message": message})
}

// readBody decodes a JSON body into v, or answers as MTN does and returns false.
func readBody(w http.ResponseWriter, r *http.Request, v any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeError(w, http.StatusBadRequest, "VALIDATION_ERROR", "The request body is too large.")
		return false
	}
	if len(bytes.TrimSpace(raw)) > 0 && !json.Valid(raw) {
		gatewayRejected(w)
		return false
	}
	if err := json.Unmarshal(raw, v); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return false
	}
	return true
}

const rejectedPage = `<html><head><title>Request Rejected</title></head><body>The requested URL was rejected. ` +
	`Please consult with your administrator.<br><br>Your support ID is: %d<br><br>` +
	`<a href='javascript:history.back();'>[Go Back]</a></body></html>`

// gatewayRejected copies the firewall in front of MTN's API, which stops a body that is not JSON
// before MTN sees it, with a 200 page.
func gatewayRejected(w http.ResponseWriter) {
	var b [8]byte
	_, _ = rand.Read(b[:])
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Pragma", "no-cache")
	h.Set("Connection", "close")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintf(w, rejectedPage, binary.BigEndian.Uint64(b[:])%1e19)
}

func (s *Service) internal(w http.ResponseWriter, err error) {
	s.logger.Error("mtn", "err", err)
	writeError(w, http.StatusInternalServerError, "INTERNAL_PROCESSING_ERROR", "An internal error occurred while processing.")
}

// uuidV4 is lower case only: MTN's sandbox refuses an upper-case id with 400.
var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func isUUID(s string) bool { return uuidV4.MatchString(s) }

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 9562 variant
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// text is a string field that MTN's sandbox also takes as a JSON number, keeping the number as written.
type text string

func (t *text) UnmarshalJSON(raw []byte) error {
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil && len(raw) > 0 && raw[0] != '"' {
		*t = text(n)
		return nil
	}
	var s *string
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	if s != nil {
		*t = text(*s)
	}
	return nil
}
