// Package httpx contains HTTP transport helpers shared by the API handlers.
package httpx

import (
	"encoding/json"
	"net/http"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type errorBody struct {
	Error errorDetail `json:"error"`
}

// Status maps an error to an HTTP status code using its apperr kind.
// Unavailable, timeout and cancellation all map to 503. Anything that is not
// a classified application error maps to 500.
func Status(err error) int {
	switch apperr.KindOf(err) {
	case apperr.KindInvalid:
		return http.StatusBadRequest
	case apperr.KindNotFound:
		return http.StatusNotFound
	case apperr.KindConflict:
		return http.StatusConflict
	case apperr.KindUnauthenticated:
		return http.StatusUnauthorized
	case apperr.KindPermissionDenied:
		return http.StatusForbidden
	case apperr.KindRateLimited:
		return http.StatusTooManyRequests
	case apperr.KindUnavailable, apperr.KindTimeout, apperr.KindCanceled:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// WriteError writes err as a JSON error response:
//
//	{"error":{"code":"...","message":"..."}}
//
// Only the stable code and the caller-safe message are written; the
// underlying cause never leaves the process. Responses for 503 and 429 carry
// a Retry-After header unless the caller has already set one.
func WriteError(w http.ResponseWriter, err error) {
	status := Status(err)
	if w.Header().Get("Retry-After") == "" {
		switch status {
		case http.StatusServiceUnavailable:
			w.Header().Set("Retry-After", "5")
		case http.StatusTooManyRequests:
			w.Header().Set("Retry-After", "1")
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorBody{
		Error: errorDetail{Code: apperr.CodeOf(err), Message: apperr.MessageOf(err)},
	})
}
