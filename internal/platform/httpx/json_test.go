package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func decodeBody(t *testing.T, contentType, body string, maxBytes int64) (struct {
	Name string `json:"name"`
}, error) {
	t.Helper()
	var dst struct {
		Name string `json:"name"`
	}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	err := DecodeJSON(httptest.NewRecorder(), req, &dst, maxBytes)
	return dst, err
}

func TestDecodeJSONAcceptsAValidBody(t *testing.T) {
	for _, ct := range []string{"application/json", "application/json; charset=utf-8"} {
		dst, err := decodeBody(t, ct, `{"name":"x"}`, 100)
		if err != nil || dst.Name != "x" {
			t.Errorf("content type %q: dst=%+v err=%v", ct, dst, err)
		}
	}
	if _, err := decodeBody(t, "application/json", " {\"name\":\"x\"} \n", 100); err != nil {
		t.Errorf("surrounding whitespace must be accepted: %v", err)
	}
}

func TestDecodeJSONRejectsBadBodies(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		body        string
		code        string
	}{
		{"no content type", "", `{"name":"x"}`, "content_type_invalid"},
		{"wrong content type", "text/plain", `{"name":"x"}`, "content_type_invalid"},
		{"not JSON", "application/json", `nope`, "body_invalid"},
		{"empty body", "application/json", ``, "body_invalid"},
		{"unknown field", "application/json", `{"name":"x","extra":1}`, "body_invalid"},
		{"wrong type", "application/json", `{"name":5}`, "body_invalid"},
		{"two values", "application/json", `{"name":"x"}{"name":"y"}`, "body_invalid"},
		{"trailing text", "application/json", `{"name":"x"} tail`, "body_invalid"},
		{"too large", "application/json", `{"name":"` + strings.Repeat("a", 200) + `"}`, "body_too_large"},
	}
	for _, tt := range tests {
		_, err := decodeBody(t, tt.contentType, tt.body, 100)
		if apperr.KindOf(err) != apperr.KindInvalid || apperr.CodeOf(err) != tt.code {
			t.Errorf("%s: err = %v (code %q), want invalid/%s", tt.name, err, apperr.CodeOf(err), tt.code)
		}
	}
}

func TestWriteJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteJSON(rec, http.StatusCreated, map[string]any{"a": 1})

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("headers = %v", rec.Header())
	}
	if strings.TrimSpace(rec.Body.String()) != `{"a":1}` {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestWriteErrorKeepsAnExistingRetryAfter(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Retry-After", "42")
	WriteError(rec, apperr.New(apperr.KindRateLimited, "rate_limited", "slow down"))

	if got := rec.Header().Get("Retry-After"); got != "42" {
		t.Fatalf("Retry-After = %q, want 42", got)
	}
}
