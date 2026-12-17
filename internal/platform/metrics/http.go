package metrics

import (
	"context"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var httpBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

var uuidSegment = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// knownSegment is every fixed word that appears in the paths of the API. A
// path segment that is not one of them is replaced in the route label, so
// requests for made-up URLs cannot create new series.
var knownSegment = map[string]bool{
	"v1": true, "me": true, "push-tokens": true, "stations": true, "latest": true, "health": true,
	"history": true, "alerts": true, "ack": true, "alert-rules": true, "farmers": true, "commands": true,
	"cancel": true, "devices": true, "replace": true, "close": true, "admin": true, "invites": true,
	"signup-requests": true, "approve": true, "reject": true, "revoke": true, "signup": true, "station-admin": true,
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// RouteLabel turns the path of a request into a label with a small number of
// possible values: IDs become {id}, other unknown segments {x}, and a path
// outside /v1 and the few fixed endpoints becomes "other".
func RouteLabel(path string) string {
	switch path {
	case "/healthz", "/readyz", "/metrics":
		return path
	}
	segments := strings.Split(strings.Trim(path, "/"), "/")
	if len(segments) < 2 || len(segments) > 8 || segments[0] != "v1" {
		return "other"
	}

	out := make([]string, len(segments))
	for i, s := range segments {
		switch {
		case knownSegment[s]:
			out[i] = s
		case uuidSegment.MatchString(s) || allDigits(s):
			out[i] = "{id}"
		default:
			out[i] = "{x}"
		}
	}
	return "/" + strings.Join(out, "/")
}

func methodLabel(m string) string {
	switch m {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
		return m
	}
	return "OTHER"
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// HTTPOptions configures the HTTP middleware.
type HTTPOptions struct {
	// Route returns the route label of a request. Nil selects RouteLabel of
	// the request path.
	Route func(*http.Request) string
}

// HTTP returns a middleware that counts requests and measures how long they
// take. It registers its metrics in reg, so it can be created once per
// registry.
func HTTP(reg *Registry, opt HTTPOptions) (func(http.Handler) http.Handler, error) {
	route := opt.Route
	if route == nil {
		route = func(r *http.Request) string { return RouteLabel(r.URL.Path) }
	}

	requests, err := reg.NewCounterVec("tgs_http_requests_total", "HTTP requests handled, by method, route and status.", "method", "route", "status")
	if err != nil {
		return nil, err
	}
	durations, err := reg.NewHistogramVec("tgs_http_request_duration_seconds", "Time taken to handle an HTTP request.", httpBuckets, "method", "route")
	if err != nil {
		return nil, err
	}
	inFlight, err := reg.NewGaugeVec("tgs_http_requests_in_flight", "HTTP requests being handled now.")
	if err != nil {
		return nil, err
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusWriter{ResponseWriter: w}
			inFlight.With().Inc()

			defer func() {
				panicked := recover()
				status := rec.status
				switch {
				case panicked != nil:
					status = http.StatusInternalServerError
				case status == 0:
					status = http.StatusOK
				}

				method, label := methodLabel(r.Method), route(r)
				requests.With(method, label, strconv.Itoa(status)).Inc()
				durations.With(method, label).Observe(time.Since(start).Seconds())
				inFlight.With().Dec()

				if panicked != nil {
					panic(panicked)
				}
			}()
			next.ServeHTTP(rec, r)
		})
	}, nil
}

// Serve serves the metrics of reg at GET /metrics on ln until ctx ends. The
// page needs no login, so ln should listen on a private address.
func Serve(ctx context.Context, ln net.Listener, reg *Registry) error {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", reg.Handler())
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		<-done
		return nil
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
