package apperr

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

var errBoom = errors.New("boom")

func TestKindOf(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want Kind
	}{
		{"nil", nil, KindInternal},
		{"plain error", errBoom, KindInternal},
		{"typed", New(KindNotFound, "station_not_found", "station not found"), KindNotFound},
		{"wrapped by fmt", fmt.Errorf("ctx: %w", New(KindConflict, "duplicate", "duplicate")), KindConflict},
		{"deadline", context.DeadlineExceeded, KindTimeout},
		{"canceled wrapped", fmt.Errorf("x: %w", context.Canceled), KindCanceled},
		{"typed wins over context", Wrap(KindUnavailable, "db_down", "database unavailable", context.DeadlineExceeded), KindUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := KindOf(tt.err); got != tt.want {
				t.Fatalf("KindOf() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestWrapKeepsCause(t *testing.T) {
	err := Wrap(KindUnavailable, "db_down", "database unavailable", errBoom)
	if !errors.Is(err, errBoom) {
		t.Fatal("errors.Is should find the wrapped cause")
	}
	want := "db_down: database unavailable: boom"
	if got := err.Error(); got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestNewWithoutCause(t *testing.T) {
	err := New(KindInvalid, "bad_input", "bad input")
	want := "bad_input: bad input"
	if got := err.Error(); got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if err.Unwrap() != nil {
		t.Fatal("Unwrap() should be nil without a cause")
	}
}

func TestCodeAndMessageOf(t *testing.T) {
	typed := Wrap(KindInvalid, "bad_input", "bad input", errBoom)
	if got := CodeOf(typed); got != "bad_input" {
		t.Fatalf("CodeOf() = %q", got)
	}
	if got := MessageOf(typed); got != "bad input" {
		t.Fatalf("MessageOf() = %q", got)
	}
	if got := CodeOf(errBoom); got != "internal" {
		t.Fatalf("CodeOf(plain) = %q", got)
	}
	if got := MessageOf(errBoom); got != "internal error" {
		t.Fatalf("MessageOf(plain) must not leak text, got %q", got)
	}
}

func TestRetryable(t *testing.T) {
	retryable := []Kind{KindUnavailable, KindTimeout, KindRateLimited}
	for _, k := range retryable {
		if !k.Retryable() {
			t.Fatalf("%v should be retryable", k)
		}
	}
	notRetryable := []Kind{
		KindInternal, KindInvalid, KindNotFound, KindConflict,
		KindUnauthenticated, KindPermissionDenied, KindCanceled,
	}
	for _, k := range notRetryable {
		if k.Retryable() {
			t.Fatalf("%v should not be retryable", k)
		}
	}
	if !IsRetryable(context.DeadlineExceeded) {
		t.Fatal("deadline exceeded should be retryable")
	}
	if IsRetryable(errBoom) {
		t.Fatal("plain error should not be retryable")
	}
}

func TestKindString(t *testing.T) {
	if got := KindNotFound.String(); got != "not_found" {
		t.Fatalf("String() = %q", got)
	}
	if got := Kind(200).String(); got != "internal" {
		t.Fatalf("unknown kind String() = %q", got)
	}
}
