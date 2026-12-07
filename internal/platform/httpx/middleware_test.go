package httpx

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/platform/logging"
	"github.com/zikriyonium/TGS/internal/platform/ratelimit"
)

var okHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
})

func TestRequestID(t *testing.T) {
	h := RequestID(okHandler)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	generated := rec.Header().Get("X-Request-Id")
	if len(generated) != 16 {
		t.Fatalf("generated ID = %q, want 16 hex characters", generated)
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-Id", "client-id-7")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("X-Request-Id"); got != "client-id-7" {
		t.Fatalf("a safe caller ID must be kept, got %q", got)
	}

	for _, bad := range []string{"has space", "semi;colon", strings.Repeat("a", 65), "new\nline"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Request-Id", bad)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("X-Request-Id"); got == bad || len(got) != 16 {
			t.Errorf("unsafe ID %q must be replaced, got %q", bad, got)
		}
	}
}

func TestRequestIDReachesTheLogger(t *testing.T) {
	var buf bytes.Buffer
	logger, err := logging.New(&buf, "info", "json", "test")
	if err != nil {
		t.Fatal(err)
	}

	h := Chain(okHandler, RequestID, AccessLog(logger))
	req := httptest.NewRequest(http.MethodGet, "/v1/x?cursor=secret", nil)
	req.Header.Set("X-Request-Id", "abc-123")
	h.ServeHTTP(httptest.NewRecorder(), req)

	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("log line is not JSON: %q: %v", buf.String(), err)
	}
	if line["request_id"] != "abc-123" || line["method"] != "GET" || line["path"] != "/v1/x" || line["status"] != float64(204) {
		t.Fatalf("unexpected access log line: %v", line)
	}
	if strings.Contains(buf.String(), "secret") {
		t.Fatal("the query string must not be logged")
	}
}

func TestRecoverTurnsAPanicInto500(t *testing.T) {
	var buf bytes.Buffer
	logger, err := logging.New(&buf, "info", "json", "test")
	if err != nil {
		t.Fatal(err)
	}
	h := Recover(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("password=hunter2")
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "hunter2") {
		t.Fatalf("the panic text leaked to the caller: %s", rec.Body.String())
	}
	if !strings.Contains(buf.String(), "hunter2") {
		t.Fatal("the panic must be logged")
	}
}

func TestRateLimit(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC))
	limiter, err := ratelimit.New(ratelimit.Config{Rate: 1, Burst: 2}, clk)
	if err != nil {
		t.Fatal(err)
	}
	key := func(r *http.Request) string { return r.Header.Get("X-Key") }
	h := RateLimit(limiter, key)(okHandler)

	call := func(k string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if k != "" {
			req.Header.Set("X-Key", k)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	for i := 0; i < 2; i++ {
		if rec := call("a"); rec.Code != http.StatusNoContent {
			t.Fatalf("request %d: status = %d, want 204", i, rec.Code)
		}
	}
	rec := call("a")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("third request: status=%d Retry-After=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
	var body map[string]map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"]["code"] != "rate_limited" {
		t.Fatalf("body = %q, err = %v", rec.Body.String(), err)
	}

	if rec := call("b"); rec.Code != http.StatusNoContent {
		t.Fatalf("another key must not be affected, status = %d", rec.Code)
	}
	for i := 0; i < 5; i++ {
		if rec := call(""); rec.Code != http.StatusNoContent {
			t.Fatalf("an empty key is not limited, status = %d", rec.Code)
		}
	}

	clk.Advance(2 * time.Second)
	if rec := call("a"); rec.Code != http.StatusNoContent {
		t.Fatalf("after waiting the key must be allowed again, status = %d", rec.Code)
	}
}

func TestChainRunsTheFirstMiddlewareOutermost(t *testing.T) {
	var order []string
	mark := func(name string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name+" in")
				next.ServeHTTP(w, r)
				order = append(order, name+" out")
			})
		}
	}
	h := Chain(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		order = append(order, "handler")
	}), mark("first"), mark("second"))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	want := "first in,second in,handler,second out,first out"
	if got := strings.Join(order, ","); got != want {
		t.Fatalf("order = %s, want %s", got, want)
	}
}

func TestClientIP(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.9:51234"
	if got := ClientIP(req); got != "203.0.113.9" {
		t.Fatalf("ClientIP() = %q", got)
	}
	req.RemoteAddr = "no-port"
	if got := ClientIP(req); got != "no-port" {
		t.Fatalf("ClientIP() without a port = %q", got)
	}
}

func TestStatusRecorderForwardsWrites(t *testing.T) {
	rec := httptest.NewRecorder()
	sr := &statusRecorder{ResponseWriter: rec}
	if _, err := sr.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if sr.status != http.StatusOK || sr.bytes != 5 || rec.Body.String() != "hello" {
		t.Fatalf("status=%d bytes=%d body=%q", sr.status, sr.bytes, rec.Body.String())
	}
	if apperr.KindOf(nil) != apperr.KindInternal {
		t.Fatal("sanity check of apperr failed")
	}
}
