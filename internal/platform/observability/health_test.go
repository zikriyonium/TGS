package observability

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func serve(t *testing.T, h http.Handler) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q is not JSON: %v", rec.Body.String(), err)
	}
	return rec.Code, body
}

func TestLiveAlwaysOK(t *testing.T) {
	h := NewHealth(time.Second)
	h.SetNotReady()
	code, body := serve(t, h.LiveHandler())
	if code != http.StatusOK || body["status"] != "ok" {
		t.Fatalf("live = %d %v", code, body)
	}
}

func TestReadyWithNoChecks(t *testing.T) {
	h := NewHealth(time.Second)
	code, body := serve(t, h.ReadyHandler())
	if code != http.StatusOK || body["status"] != "ok" {
		t.Fatalf("ready = %d %v", code, body)
	}
}

func TestReadyAllChecksPass(t *testing.T) {
	h := NewHealth(time.Second)
	if err := h.Register("db", func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	code, body := serve(t, h.ReadyHandler())
	checks, _ := body["checks"].(map[string]any)
	if code != http.StatusOK || checks["db"] != "ok" {
		t.Fatalf("ready = %d %v", code, body)
	}
}

func TestReadyFailingCheckDoesNotLeakError(t *testing.T) {
	h := NewHealth(time.Second)
	_ = h.Register("db", func(context.Context) error { return errors.New("password=hunter2 refused") })
	_ = h.Register("cache", func(context.Context) error { return nil })

	rec := httptest.NewRecorder()
	h.ReadyHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d, want 503", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	checks, _ := body["checks"].(map[string]any)
	if body["status"] != "unavailable" || checks["db"] != "fail" || checks["cache"] != "ok" {
		t.Fatalf("unexpected body: %v", body)
	}
	if got := rec.Body.String(); len(got) == 0 || containsAny(got, "hunter2", "refused") {
		t.Fatalf("error text leaked into response: %s", got)
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
	}
	return false
}

func TestReadySlowCheckTimesOut(t *testing.T) {
	h := NewHealth(50 * time.Millisecond)
	_ = h.Register("slow", func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})

	start := time.Now()
	code, body := serve(t, h.ReadyHandler())
	checks, _ := body["checks"].(map[string]any)
	if code != http.StatusServiceUnavailable || checks["slow"] != "fail" {
		t.Fatalf("ready = %d %v", code, body)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("readiness took too long: %v", elapsed)
	}
}

func TestReadyPanickingCheckIsFailure(t *testing.T) {
	h := NewHealth(time.Second)
	_ = h.Register("boom", func(context.Context) error { panic("kaboom") })

	code, body := serve(t, h.ReadyHandler())
	checks, _ := body["checks"].(map[string]any)
	if code != http.StatusServiceUnavailable || checks["boom"] != "fail" {
		t.Fatalf("ready = %d %v", code, body)
	}
}

func TestSetNotReady(t *testing.T) {
	h := NewHealth(time.Second)
	h.SetNotReady()
	code, body := serve(t, h.ReadyHandler())
	if code != http.StatusServiceUnavailable || body["status"] != "shutting_down" {
		t.Fatalf("ready = %d %v", code, body)
	}
}

func TestRegisterValidation(t *testing.T) {
	h := NewHealth(time.Second)
	ok := func(context.Context) error { return nil }

	if err := h.Register("  ", ok); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("empty name error = %v", err)
	}
	if err := h.Register("x", nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("nil check error = %v", err)
	}
	if err := h.Register("x", ok); err != nil {
		t.Fatalf("first register error = %v", err)
	}
	if err := h.Register("x", ok); apperr.KindOf(err) != apperr.KindConflict {
		t.Fatalf("duplicate register error = %v", err)
	}
}
