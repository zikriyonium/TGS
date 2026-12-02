// Command api is the TANZIL GEO SENTINEL REST API server.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/buildinfo"
	"github.com/zikriyonium/TGS/internal/platform/config"
	"github.com/zikriyonium/TGS/internal/platform/httpserver"
	"github.com/zikriyonium/TGS/internal/platform/logging"
	"github.com/zikriyonium/TGS/internal/platform/observability"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "fatal: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}

	logger, err := logging.New(os.Stdout, cfg.LogLevel, cfg.LogFormat, cfg.ServiceName)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	health := observability.NewHealth(2 * time.Second)

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.LiveHandler())
	mux.Handle("GET /readyz", health.ReadyHandler())

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           mux,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}

	go func() {
		<-ctx.Done()
		logger.Info("shutdown signal received")
		health.SetNotReady()
	}()

	logger.Info("starting api", "build", buildinfo.String(), "addr", cfg.HTTPAddr, "env", cfg.Env)
	if err := httpserver.Run(ctx, srv, cfg.ShutdownTimeout); err != nil {
		return err
	}
	logger.Info("api stopped cleanly")
	return nil
}
