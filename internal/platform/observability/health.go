// Package observability provides health and readiness endpoints.
package observability

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// Check reports whether a dependency is healthy. It must honour ctx.
type Check func(ctx context.Context) error

// Health serves liveness and readiness endpoints.
type Health struct {
	timeout  time.Duration
	notReady atomic.Bool

	mu     sync.RWMutex
	checks map[string]Check
}

// NewHealth creates a Health whose readiness checks share one timeout.
// A non-positive timeout defaults to two seconds.
func NewHealth(timeout time.Duration) *Health {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	return &Health{timeout: timeout, checks: make(map[string]Check)}
}

// Register adds a named readiness check. Names must be unique.
func (h *Health) Register(name string, c Check) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return apperr.New(apperr.KindInvalid, "health_check_name_empty", "health check name must not be empty")
	}
	if c == nil {
		return apperr.New(apperr.KindInvalid, "health_check_nil", "health check function must not be nil")
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.checks[name]; exists {
		return apperr.New(apperr.KindConflict, "health_check_duplicate",
			fmt.Sprintf("health check %q is already registered", name))
	}
	h.checks[name] = c
	return nil
}

// SetNotReady makes readiness fail from now on. Call it as soon as graceful
// shutdown begins so load balancers stop sending new traffic.
func (h *Health) SetNotReady() {
	h.notReady.Store(true)
}

type report struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks,omitempty"`
}

// LiveHandler reports that the process is running. It never calls checks.
func (h *Health) LiveHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, report{Status: "ok"})
	})
}

// ReadyHandler runs every registered check and reports 200 only when all
// pass. Responses contain check names and ok/fail, never error text.
func (h *Health) ReadyHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.notReady.Load() {
			writeJSON(w, http.StatusServiceUnavailable, report{Status: "shutting_down"})
			return
		}

		results := h.runAll(r.Context(), h.snapshot())

		status, code := "ok", http.StatusOK
		for _, s := range results {
			if s != "ok" {
				status, code = "unavailable", http.StatusServiceUnavailable
				break
			}
		}
		writeJSON(w, code, report{Status: status, Checks: results})
	})
}

func (h *Health) snapshot() map[string]Check {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[string]Check, len(h.checks))
	for name, c := range h.checks {
		out[name] = c
	}
	return out
}

func (h *Health) runAll(parent context.Context, checks map[string]Check) map[string]string {
	ctx, cancel := context.WithTimeout(parent, h.timeout)
	defer cancel()

	results := make(map[string]string, len(checks))
	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	for name, c := range checks {
		wg.Add(1)
		go func(name string, c Check) {
			defer wg.Done()
			status := "ok"
			if err := runOne(ctx, c); err != nil {
				status = "fail"
			}
			mu.Lock()
			results[name] = status
			mu.Unlock()
		}(name, c)
	}
	wg.Wait()
	return results
}

// runOne runs c in its own goroutine so that a check that ignores ctx cannot
// block the response past the timeout. A panic inside the check is reported
// as an error.
func runOne(ctx context.Context, c Check) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("health check panicked: %v", r)
			}
		}()
		done <- c(ctx)
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
