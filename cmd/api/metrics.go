package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/buildinfo"
	"github.com/zikriyonium/TGS/internal/platform/metrics"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

// newHTTPMetrics creates the metrics of the API process and returns the
// middleware that measures the requests. If TGS_METRICS_ADDR is set it also
// serves the metrics there (GET /metrics); that page needs no login, so use a
// private address such as 127.0.0.1:9090.
func newHTTPMetrics(ctx context.Context, logger *slog.Logger, pool *pgxpool.Pool) (func(http.Handler) http.Handler, error) {
	reg := metrics.NewRegistry()
	if err := metrics.RegisterRuntime(reg, buildinfo.Version, buildinfo.Commit, buildinfo.Date); err != nil {
		return nil, err
	}
	if err := postgres.RegisterPoolMetrics(reg, postgres.PoolStatsOf(pool)); err != nil {
		return nil, err
	}
	middleware, err := metrics.HTTP(reg, metrics.HTTPOptions{})
	if err != nil {
		return nil, err
	}

	if addr := os.Getenv("TGS_METRICS_ADDR"); addr != "" {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return nil, apperr.Wrap(apperr.KindInvalid, "config_invalid", "TGS_METRICS_ADDR cannot be listened on", err)
		}
		go func() {
			if err := metrics.Serve(ctx, ln, reg); err != nil {
				logger.Error("the metrics server stopped", "error", err)
			}
		}()
		logger.Info("metrics are served", "addr", ln.Addr().String())
	}
	return middleware, nil
}
