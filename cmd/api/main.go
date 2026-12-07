// Command api is the TANZIL GEO SENTINEL REST API server.
//
// Environment (required): TGS_DATABASE_URL, TGS_OIDC_ISSUER and
// TGS_OIDC_AUDIENCE. Optional: TGS_OIDC_JWKS_URL (default: the issuer's
// protocol/openid-connect/certs endpoint) and TGS_OIDC_ALLOW_INSECURE_HTTP=true
// (local development only, allows an http:// JWKS URL), plus the common TGS_*
// settings (TGS_HTTP_ADDR and so on).
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/zikriyonium/TGS/internal/api"
	apipg "github.com/zikriyonium/TGS/internal/api/pgstore"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/buildinfo"
	"github.com/zikriyonium/TGS/internal/platform/config"
	"github.com/zikriyonium/TGS/internal/platform/httpserver"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
	"github.com/zikriyonium/TGS/internal/platform/logging"
	"github.com/zikriyonium/TGS/internal/platform/observability"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/platform/ratelimit"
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

	dbURL := os.Getenv("TGS_DATABASE_URL")
	issuer := os.Getenv("TGS_OIDC_ISSUER")
	audience := os.Getenv("TGS_OIDC_AUDIENCE")
	if dbURL == "" || issuer == "" || audience == "" {
		return apperr.New(apperr.KindInvalid, "config_invalid", "TGS_DATABASE_URL, TGS_OIDC_ISSUER and TGS_OIDC_AUDIENCE must be set")
	}
	jwksURL := os.Getenv("TGS_OIDC_JWKS_URL")
	if jwksURL == "" {
		jwksURL = strings.TrimRight(issuer, "/") + "/protocol/openid-connect/certs"
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := postgres.Connect(ctx, postgres.Options{URL: dbURL})
	if err != nil {
		return err
	}
	defer pool.Close()

	store, err := apipg.New(pool)
	if err != nil {
		return err
	}
	resolver, err := apipg.NewResolver(pool)
	if err != nil {
		return err
	}

	keys, err := identity.NewRemoteKeySet(identity.RemoteConfig{
		URL:               jwksURL,
		AllowInsecureHTTP: os.Getenv("TGS_OIDC_ALLOW_INSECURE_HTTP") == "true",
	}, nil)
	if err != nil {
		return err
	}
	verifier, err := identity.NewVerifier(identity.Config{Issuer: issuer, Audience: audience}, keys, nil)
	if err != nil {
		return err
	}
	authenticate, err := identity.Authenticate(verifier, resolver, logger)
	if err != nil {
		return err
	}

	server, err := api.New(api.Deps{Reader: store, PushTokens: store, Alerts: api.NoAlerts{}, Logger: logger})
	if err != nil {
		return err
	}

	ipLimiter, err := ratelimit.New(ratelimit.Config{Rate: 20, Burst: 40}, nil)
	if err != nil {
		return err
	}
	userLimiter, err := ratelimit.New(ratelimit.Config{Rate: 10, Burst: 30}, nil)
	if err != nil {
		return err
	}
	userKey := func(r *http.Request) string {
		if p, ok := identity.PrincipalFromContext(r.Context()); ok {
			return p.ID
		}
		return ""
	}

	apiHandler := httpx.Chain(server.Routes(),
		httpx.RequestID,
		httpx.AccessLog(logger),
		httpx.Recover(logger),
		httpx.RateLimit(ipLimiter, httpx.ClientIP),
		authenticate,
		httpx.RateLimit(userLimiter, userKey),
	)

	health := observability.NewHealth(2 * time.Second)
	if err := health.Register("database", postgres.HealthCheck(pool)); err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.LiveHandler())
	mux.Handle("GET /readyz", health.ReadyHandler())
	mux.Handle("/", apiHandler)

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           mux,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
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
