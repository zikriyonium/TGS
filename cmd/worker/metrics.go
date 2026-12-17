package main

import (
	"context"
	"log/slog"
	"net"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/ingestion"
	"github.com/zikriyonium/TGS/internal/jobs"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/buildinfo"
	"github.com/zikriyonium/TGS/internal/platform/metrics"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

// startMetrics serves the metrics of the worker if TGS_METRICS_ADDR is set (for
// example 127.0.0.1:9091; the page needs no login, so use a private address).
// Without it nothing is registered or served.
func startMetrics(ctx context.Context, logger *slog.Logger, pool *pgxpool.Pool, runner *jobs.Runner, processor *ingestion.Processor) error {
	addr := os.Getenv("TGS_METRICS_ADDR")
	if addr == "" {
		return nil
	}

	reg := metrics.NewRegistry()
	if err := metrics.RegisterRuntime(reg, buildinfo.Version, buildinfo.Commit, buildinfo.Date); err != nil {
		return err
	}
	if err := postgres.RegisterPoolMetrics(reg, postgres.PoolStatsOf(pool)); err != nil {
		return err
	}
	if err := jobs.RegisterMetrics(reg, runner); err != nil {
		return err
	}
	if err := ingestion.RegisterMetrics(reg, processor.Stats); err != nil {
		return err
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return apperr.Wrap(apperr.KindInvalid, "config_invalid", "TGS_METRICS_ADDR cannot be listened on", err)
	}
	go func() {
		if err := metrics.Serve(ctx, ln, reg); err != nil {
			logger.Error("the metrics server stopped", "error", err)
		}
	}()
	logger.Info("metrics are served", "addr", ln.Addr().String())
	return nil
}
