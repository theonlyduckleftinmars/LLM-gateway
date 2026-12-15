package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/gateway"
)

type apiError struct {
	status int
	msg    string
}

// errors holds one status and one fixed sentence per code; nothing request-derived reaches a message.
var errorTable = map[string]apiError{
	"bad_request":        {http.StatusBadRequest, "The request body is malformed."},
	"unauthorized":       {http.StatusUnauthorized, "Missing or invalid credentials."},
	"not_found":          {http.StatusNotFound, "That was not found."},
	"method_not_allowed": {http.StatusMethodNotAllowed, "That method is not allowed here."},
	"unknown_attempt":    {http.StatusNotFound, "The attempt is unknown or has expired."},
	"payload_too_large":  {http.StatusRequestEntityTooLarge, "The request body is too large."},
	"invalid_request":    {http.StatusUnprocessableEntity, "The request is not valid."},
	"unknown_verdict":    {http.StatusUnprocessableEntity, "The verdict is not allowed for this feature."},
	"budget_exhausted":   {http.StatusTooManyRequests, "The daily budget is exhausted."},
	"internal_error":     {http.StatusInternalServerError, "Internal error."},
	"all_failed":         {http.StatusServiceUnavailable, "Every provider failed."},
	"store_unavailable":  {http.StatusServiceUnavailable, "The store is unavailable."},
	"deadline":           {http.StatusGatewayTimeout, "The request deadline passed."},
}

// reply is what a route returns; the wrapper writes and logs it.
type reply struct {
	status int
	code   string // set on errors
	data   any
}

func ok(data any) reply { return reply{status: http.StatusOK, data: data} }

func fail(code string) reply { return reply{status: errorTable[code].status, code: code} }

// codeOf maps a gateway error to an error code.
func codeOf(err error) string {
	var ve *gateway.ValidationError
	for _, m := range []struct {
		err  error
		code string
	}{
		{gateway.ErrBudget, "budget_exhausted"}, {gateway.ErrAllFailed, "all_failed"},
		{gateway.ErrDeadline, "deadline"}, {gateway.ErrStore, "store_unavailable"},
		{gateway.ErrUnknownAttempt, "unknown_attempt"}, {gateway.ErrUnknownVerdict, "unknown_verdict"},
	} {
		if errors.Is(err, m.err) {
			return m.code
		}
	}
	if errors.As(err, &ve) {
		return "invalid_request"
	}
	return "internal_error"
}

func newRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // crypto/rand does not fail on supported platforms
	return hex.EncodeToString(b)
}

func write(w http.ResponseWriter, rid string, r reply) {
	body := map[string]any{"success": r.code == "", "data": r.data, "error": nil, "meta": nil}
	if r.code != "" {
		body["data"] = nil
		body["error"] = map[string]string{"code": r.code, "message": errorTable[r.code].msg, "request_id": rid}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-Id", rid)
	w.WriteHeader(r.status)
	if r.status == http.StatusNoContent {
		return
	}
	_ = json.NewEncoder(w).Encode(body)
}
