package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestStatus(t *testing.T) {
	tests := []struct {
		err  error
		want int
	}{
		{apperr.New(apperr.KindInvalid, "c", "m"), http.StatusBadRequest},
		{apperr.New(apperr.KindNotFound, "c", "m"), http.StatusNotFound},
		{apperr.New(apperr.KindConflict, "c", "m"), http.StatusConflict},
		{apperr.New(apperr.KindUnauthenticated, "c", "m"), http.StatusUnauthorized},
		{apperr.New(apperr.KindPermissionDenied, "c", "m"), http.StatusForbidden},
		{apperr.New(apperr.KindRateLimited, "c", "m"), http.StatusTooManyRequests},
		{apperr.New(apperr.KindUnavailable, "c", "m"), http.StatusServiceUnavailable},
		{apperr.New(apperr.KindTimeout, "c", "m"), http.StatusServiceUnavailable},
		{apperr.New(apperr.KindCanceled, "c", "m"), http.StatusServiceUnavailable},
		{apperr.New(apperr.KindInternal, "c", "m"), http.StatusInternalServerError},
		{errors.New("boom"), http.StatusInternalServerError},
		{context.DeadlineExceeded, http.StatusServiceUnavailable},
		{nil, http.StatusInternalServerError},
	}
	for _, tt := range tests {
		if got := Status(tt.err); got != tt.want {
			t.Errorf("Status(%v) = %d, want %d", tt.err, got, tt.want)
		}
	}
}

func TestWriteErrorBodyAndHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteError(rec, apperr.New(apperr.KindNotFound, "station_not_found", "station not found"))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}

	var body map[string]map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q is not the expected JSON: %v", rec.Body.String(), err)
	}
	if body["error"]["code"] != "station_not_found" || body["error"]["message"] != "station not found" {
		t.Fatalf("unexpected body: %v", body)
	}
}

func TestWriteErrorRetryAfter(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteError(rec, apperr.New(apperr.KindUnavailable, "down", "down"))
	if got := rec.Header().Get("Retry-After"); got != "5" {
		t.Fatalf("503 Retry-After = %q, want 5", got)
	}

	rec = httptest.NewRecorder()
	WriteError(rec, apperr.New(apperr.KindRateLimited, "slow", "slow down"))
	if got := rec.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("429 Retry-After = %q, want 1", got)
	}

	rec = httptest.NewRecorder()
	WriteError(rec, apperr.New(apperr.KindInvalid, "bad", "bad"))
	if got := rec.Header().Get("Retry-After"); got != "" {
		t.Fatalf("400 should not carry Retry-After, got %q", got)
	}
}

func TestWriteErrorDoesNotLeakUnclassifiedErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteError(rec, errors.New("password=hunter2 refused by db at 10.0.0.5"))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if body := rec.Body.String(); strings.Contains(body, "hunter2") || strings.Contains(body, "10.0.0.5") {
		t.Fatalf("internal error text leaked: %s", body)
	}
	if !strings.Contains(rec.Body.String(), "internal error") {
		t.Fatalf("expected generic message, got %s", rec.Body.String())
	}
}
