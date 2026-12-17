// Command api is the TANZIL GEO SENTINEL REST API server.
//
// Environment (required): TGS_DATABASE_URL, TGS_OIDC_ISSUER and
// TGS_OIDC_AUDIENCE. Optional: TGS_OIDC_JWKS_URL (default: the issuer's
// protocol/openid-connect/certs endpoint) and TGS_OIDC_ALLOW_INSECURE_HTTP=true
// (local development only, allows http:// to Keycloak), plus the common TGS_*
// settings (TGS_HTTP_ADDR and so on).
//
// Station-admin sign-up is switched on by setting TGS_KEYCLOAK_CLIENT_SECRET
// (the secret of the service account of the Keycloak client). Then
// TGS_KEYCLOAK_URL (Keycloak's address without /realms) is required;
// TGS_KEYCLOAK_REALM (default tgs) and TGS_KEYCLOAK_CLIENT_ID (default
// tgs-backend) are optional. Without the secret the sign-up endpoints do not
// exist (they answer 404). The fleet administration endpoints (stations and
// devices) are always available to platform admins.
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

	"github.com/zikriyonium/TGS/internal/access"
	accesspg "github.com/zikriyonium/TGS/internal/access/pgstore"
	alertspg "github.com/zikriyonium/TGS/internal/alerts/pgstore"
	"github.com/zikriyonium/TGS/internal/api"
	apipg "github.com/zikriyonium/TGS/internal/api/pgstore"
	auditpg "github.com/zikriyonium/TGS/internal/audit/pgstore"
	"github.com/zikriyonium/TGS/internal/commands"
	commandspg "github.com/zikriyonium/TGS/internal/commands/pgstore"
	devicespg "github.com/zikriyonium/TGS/internal/devices/pgstore"
	"github.com/zikriyonium/TGS/internal/fleet"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/identity/keycloakadmin"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/buildinfo"
	"github.com/zikriyonium/TGS/internal/platform/config"
	"github.com/zikriyonium/TGS/internal/platform/httpserver"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
	"github.com/zikriyonium/TGS/internal/platform/logging"
	"github.com/zikriyonium/TGS/internal/platform/observability"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/platform/ratelimit"
	"github.com/zikriyonium/TGS/internal/signup"
	signuppg "github.com/zikriyonium/TGS/internal/signup/pgstore"
	stationspg "github.com/zikriyonium/TGS/internal/stations/pgstore"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "fatal: %v\n", err)
		os.Exit(1)
	}
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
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
	insecureHTTP := os.Getenv("TGS_OIDC_ALLOW_INSECURE_HTTP") == "true"

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := postgres.Connect(ctx, postgres.Options{URL: dbURL})
	if err != nil {
		return err
	}
	defer pool.Close()

	logger, stopAudit, _, err := startAudit(logger, pool, "api")
	if err != nil {
		return err
	}
	defer stopAudit()

	httpMetrics, err := newHTTPMetrics(ctx, logger, pool)
	if err != nil {
		return err
	}

	store, err := apipg.New(pool)
	if err != nil {
		return err
	}
	resolver, err := apipg.NewResolver(pool)
	if err != nil {
		return err
	}

	keys, err := identity.NewRemoteKeySet(identity.RemoteConfig{URL: jwksURL, AllowInsecureHTTP: insecureHTTP}, nil)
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

	alertStore, err := alertspg.New(pool)
	if err != nil {
		return err
	}
	server, err := api.New(api.Deps{Reader: store, PushTokens: store, Alerts: api.NewAlertsFromStore(alertStore, nil), Logger: logger})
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

	// authenticated wraps a handler in the chain every signed-in endpoint uses.
	authenticated := func(h http.Handler) http.Handler {
		return httpx.Chain(h,
			httpMetrics,
			httpx.RequestID,
			httpx.AccessLog(logger),
			httpx.Recover(logger),
			httpx.RateLimit(ipLimiter, httpx.ClientIP),
			authenticate,
			httpx.RateLimit(userLimiter, userKey),
		)
	}

	health := observability.NewHealth(2 * time.Second)
	if err := health.Register("database", postgres.HealthCheck(pool)); err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", health.LiveHandler())
	mux.Handle("GET /readyz", health.ReadyHandler())

	stationStore, err := stationspg.New(pool)
	if err != nil {
		return err
	}
	deviceStore, err := devicespg.New(pool)
	if err != nil {
		return err
	}
	fleetService, err := fleet.NewService(fleet.Deps{Stations: stationStore, Devices: deviceStore, Logger: logger})
	if err != nil {
		return err
	}
	fleetAPI, err := api.NewFleet(fleetService, logger)
	if err != nil {
		return err
	}
	fleetHandler := authenticated(fleetAPI.Routes())

	auditStore, err := auditpg.New(pool)
	if err != nil {
		return err
	}
	auditAPI, err := api.NewAudit(auditStore, logger)
	if err != nil {
		return err
	}
	mux.Handle("GET /v1/admin/audit", authenticated(auditAPI.Routes()))

	commandStore, err := commandspg.New(pool)
	if err != nil {
		return err
	}
	commandService, err := commands.NewService(commands.Config{Store: commandStore, Stations: stationStore, Logger: logger})
	if err != nil {
		return err
	}
	commandAPI, err := api.NewCommands(commandService, store, logger)
	if err != nil {
		return err
	}
	commandHandler := authenticated(commandAPI.Routes())
	mux.Handle("POST /v1/stations/{stationId}/commands", commandHandler)
	mux.Handle("GET /v1/stations/{stationId}/commands", commandHandler)
	mux.Handle("GET /v1/stations/{stationId}/commands/{commandId}", commandHandler)
	mux.Handle("POST /v1/stations/{stationId}/commands/{commandId}/cancel", commandHandler)
	for _, pattern := range []string{"/v1/admin/stations", "/v1/admin/stations/", "/v1/admin/devices", "/v1/admin/devices/"} {
		mux.Handle(pattern, fleetHandler)
	}
		alertRules, err := api.NewAlertRules(api.AlertRulesDeps{Reader: store, Overrides: alertStore, Logger: logger})
	if err != nil {
		return err
	}
	ruleHandler := authenticated(alertRules.Routes())
	mux.Handle("GET /v1/stations/{stationId}/alert-rules", ruleHandler)
	mux.Handle("PUT /v1/stations/{stationId}/alert-rules/{metric}/{direction}", ruleHandler)
	mux.Handle("DELETE /v1/stations/{stationId}/alert-rules/{metric}/{direction}", ruleHandler)

	if secret := os.Getenv("TGS_KEYCLOAK_CLIENT_SECRET"); secret != "" {
		kcURL := os.Getenv("TGS_KEYCLOAK_URL")
		if kcURL == "" {
			return apperr.New(apperr.KindInvalid, "config_invalid", "TGS_KEYCLOAK_URL must be set when TGS_KEYCLOAK_CLIENT_SECRET is set")
		}
		idp, err := keycloakadmin.New(keycloakadmin.Config{
			BaseURL:           kcURL,
			Realm:             envOr("TGS_KEYCLOAK_REALM", "tgs"),
			ClientID:          envOr("TGS_KEYCLOAK_CLIENT_ID", "tgs-backend"),
			ClientSecret:      secret,
			AllowInsecureHTTP: insecureHTTP,
		}, nil)
		if err != nil {
			return err
		}
		signupStore, err := signuppg.New(pool)
		if err != nil {
			return err
		}
		signupService, err := signup.NewService(signup.Deps{Store: signupStore, Identity: idp, Logger: logger})
		if err != nil {
			return err
		}
		admin, err := api.NewAdmin(signupService, logger)
		if err != nil {
			return err
		}

		// The sign-up endpoint is public: the invite code is the credential.
		// It gets a much stricter limit than the rest.
		signupLimiter, err := ratelimit.New(ratelimit.Config{Rate: 5.0 / 60.0, Burst: 5}, nil)
		if err != nil {
			return err
		}
		mux.Handle("POST /v1/signup/station-admin", httpx.Chain(admin.PublicRoutes(),
			httpx.RequestID,
			httpx.AccessLog(logger),
			httpx.Recover(logger),
			httpx.RateLimit(signupLimiter, httpx.ClientIP),
		))
		mux.Handle("/v1/admin/", authenticated(admin.Routes()))
		accessStore, err := accesspg.New(pool)
		if err != nil {
			return err
		}
		accessService, err := access.NewService(access.Config{
			Store:                accessStore,
			Directory:            idp,
			AllowUnverifiedEmail: os.Getenv("TGS_ALLOW_UNVERIFIED_FARMER_EMAIL") == "true",
			Logger:               logger,
		})
		if err != nil {
			return err
		}
		farmers, err := api.NewFarmers(accessService, store, logger)
		if err != nil {
			return err
		}
		farmerHandler := authenticated(farmers.Routes())
		mux.Handle("GET /v1/stations/{stationId}/farmers", farmerHandler)
		mux.Handle("POST /v1/stations/{stationId}/farmers", farmerHandler)
		mux.Handle("DELETE /v1/stations/{stationId}/farmers/{accessId}", farmerHandler)
		logger.Info("farmer access management is enabled")
	}

	mux.Handle("/", authenticated(server.Routes()))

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
