package metrics

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestHTTPMiddleware(t *testing.T) {
	reg := NewRegistry()
	mw, err := HTTP(reg, HTTPOptions{})
	if err != nil {
		t.Fatal(err)
	}
	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/stations/018f0000-0000-7000-8000-00000000000a":
			w.WriteHeader(http.StatusNotFound)
		case "/v1/me":
			_, _ = w.Write([]byte("hello"))
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	do := func(method, path string) {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path, nil))
	}

	do("GET", "/v1/me")
	do("GET", "/v1/me")
	do("GET", "/v1/stations/018f0000-0000-7000-8000-00000000000a")
	do("BREW", "/nothing/here")

	out := reg.Gather()
	for _, want := range []string{
		"tgs_http_requests_total{method=\"GET\",route=\"/v1/me\",status=\"200\"} 2\n",
		"tgs_http_requests_total{method=\"GET\",route=\"/v1/stations/{id}\",status=\"404\"} 1\n",
		"tgs_http_requests_total{method=\"OTHER\",route=\"other\",status=\"503\"} 1\n",
		"tgs_http_request_duration_seconds_count{method=\"GET\",route=\"/v1/me\"} 2\n",
		"tgs_http_requests_in_flight 0\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
}

func TestInFlightAndPanics(t *testing.T) {
	reg := NewRegistry()
	mw, err := HTTP(reg, HTTPOptions{})
	if err != nil {
		t.Fatal(err)
	}

	var during string
	inner := mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { during = reg.Gather() }))
	inner.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/me", nil))
	if !strings.Contains(during, "tgs_http_requests_in_flight 1\n") {
		t.Errorf("a request being handled must show as in flight:\n%s", during)
	}

	boom := mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic must go on to the next handler")
			}
		}()
		boom.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/me", nil))
	}()

	out := reg.Gather()
	if !strings.Contains(out, "tgs_http_requests_in_flight 0\n") {
		t.Errorf("a panic must not leave a request in flight:\n%s", out)
	}
	if !strings.Contains(out, "tgs_http_requests_total{method=\"GET\",route=\"/v1/me\",status=\"500\"} 1\n") {
		t.Errorf("a panic must count as a 500:\n%s", out)
	}
}

func TestACustomRoute(t *testing.T) {
	reg := NewRegistry()
	mw, err := HTTP(reg, HTTPOptions{Route: func(*http.Request) string { return "fixed" }})
	if err != nil {
		t.Fatal(err)
	}
	mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/anything", nil))
	if !strings.Contains(reg.Gather(), "route=\"fixed\"") {
		t.Errorf("the custom route must be used:\n%s", reg.Gather())
	}
}

func TestHTTPCanBeRegisteredOncePerRegistry(t *testing.T) {
	reg := NewRegistry()
	if _, err := HTTP(reg, HTTPOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := HTTP(reg, HTTPOptions{}); apperr.CodeOf(err) != "metrics_exists" {
		t.Fatalf("the second registration: %v", err)
	}
}

func TestRouteLabel(t *testing.T) {
	tests := map[string]string{
		"/healthz": "/healthz",
		"/readyz":  "/readyz",
		"/metrics": "/metrics",
		"/":        "other",
		"/v1":      "other",
		"/etc/passwd":                    "other",
		"/v1/a/b/c/d/e/f/g/h":            "other",
		"/v1/me":                         "/v1/me",
		"/v1/stations":                   "/v1/stations",
		"/v1/me/push-tokens/123":         "/v1/me/push-tokens/{id}",
		"/v1/stations/018f0000-0000-7000-8000-00000000000a/latest":                  "/v1/stations/{id}/latest",
		"/v1/stations/018f0000-0000-7000-8000-00000000000a/alerts/abc-def/ack":      "/v1/stations/{id}/alerts/{x}/ack",
		"/v1/stations/018f0000-0000-7000-8000-00000000000a/alert-rules/rain_mm/above": "/v1/stations/{id}/alert-rules/{x}/{x}",
		"/v1/admin/devices/ESP32-S3-SIM-000001/revoke":                              "/v1/admin/devices/{x}/revoke",
		"/v1/stations/not-a-uuid":                                                   "/v1/stations/{x}",
		"/v1/totally/made/up":                                                       "/v1/{x}/{x}/{x}",
	}
	for path, want := range tests {
		if got := RouteLabel(path); got != want {
			t.Errorf("RouteLabel(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestServe(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	must(reg.NewCounterVec("served_total", "x")).With().Inc()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, ln, reg) }()
	base := "http://" + ln.Addr().String()

	resp, err := http.Get(base + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "served_total 1\n") {
		t.Fatalf("GET /metrics: %d %q", resp.StatusCode, body)
	}

	other, err := http.Get(base + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = other.Body.Close()
	if other.StatusCode != http.StatusNotFound {
		t.Errorf("GET /: %d, want 404 (only /metrics is served)", other.StatusCode)
	}
	post, err := http.Post(base+"/metrics", "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	_ = post.Body.Close()
	if post.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /metrics: %d, want 405", post.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop when the context ended")
	}
}

func TestRuntimeMetrics(t *testing.T) {
	reg := NewRegistry()
	if err := RegisterRuntime(reg, "v1.2.3", "abc123", "2026-12-01"); err != nil {
		t.Fatal(err)
	}
	out := reg.Gather()
	for _, want := range []string{
		"tgs_build_info{version=\"v1.2.3\",commit=\"abc123\",date=\"2026-12-01\"} 1\n",
		"# TYPE go_goroutines gauge\n",
		"# TYPE go_memstats_alloc_bytes gauge\n",
		"# TYPE go_gc_cycles_total counter\n",
		"# TYPE process_start_time_seconds gauge\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q", want)
		}
	}
	if strings.Contains(out, "go_goroutines 0\n") {
		t.Error("there is at least one goroutine")
	}
	if err := RegisterRuntime(reg, "x", "y", "z"); apperr.CodeOf(err) != "metrics_exists" {
		t.Errorf("registering twice: %v", err)
	}
}
