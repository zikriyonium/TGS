package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/audit"
	auditpg "github.com/zikriyonium/TGS/internal/audit/pgstore"
	"github.com/zikriyonium/TGS/internal/jobs"
)

// auditRetention is how long audit events are kept. PROPOSED: two years.
const auditRetention = 730 * 24 * time.Hour

// startAudit wraps the logger so that its "audit" messages are also stored in
// the database. It returns the new logger, a function that writes what is left
// (call it when the process ends, before the database pool is closed) and the
// job that deletes old events. base is the logger without the wrapper; it is
// used for the writer's own warnings.
func startAudit(base *slog.Logger, pool *pgxpool.Pool, source string) (*slog.Logger, func(), jobs.Job, error) {
	store, err := auditpg.New(pool)
	if err != nil {
		return nil, nil, jobs.Job{}, err
	}
	writer, err := audit.NewWriter(audit.WriterConfig{Store: store, Logger: base})
	if err != nil {
		return nil, nil, jobs.Job{}, err
	}
	purge, err := audit.PurgeJob(store, auditRetention, nil, base)
	if err != nil {
		return nil, nil, jobs.Job{}, err
	}

	logger := slog.New(audit.NewHandler(base.Handler(), writer, source))
	stop := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := writer.Close(ctx); err != nil {
			base.Error("audit events were lost", "error", err)
		}
	}
	return logger, stop, purge, nil
}
