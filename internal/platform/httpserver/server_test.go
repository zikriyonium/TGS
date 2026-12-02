package httpserver

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestRunStopsCleanlyOnContextCancel(t *testing.T) {
	srv := &http.Server{
		Addr:              "127.0.0.1:0",
		Handler:           http.NewServeMux(),
		ReadHeaderTimeout: time.Second,
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()

	if err := Run(ctx, srv, 2*time.Second); err != nil {
		t.Fatalf("Run() error = %v, want nil after clean shutdown", err)
	}
}

func TestRunReturnsListenError(t *testing.T) {
	srv := &http.Server{
		Addr:              "invalid-address",
		Handler:           http.NewServeMux(),
		ReadHeaderTimeout: time.Second,
	}

	err := Run(context.Background(), srv, time.Second)
	if err == nil {
		t.Fatal("Run() expected an error for an invalid address")
	}
	if apperr.CodeOf(err) != "http_listen_failed" {
		t.Fatalf("code = %q, want http_listen_failed", apperr.CodeOf(err))
	}
}
