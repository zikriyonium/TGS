package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

// PartitionStore manages the daily partitions of the raw telemetry table.
type PartitionStore interface {
	EnsurePartitions(ctx context.Context, from time.Time, days int) (int, error)
	DropPartitionsBefore(ctx context.Context, cutoff time.Time) (int, error)
}

// DeadLetterPurger deletes old dead letters.
type DeadLetterPurger interface {
	PurgeBefore(ctx context.Context, before time.Time) (int, error)
}

// EnsurePartitionsJob returns the work function that creates the telemetry
// partitions for today and the next daysAhead days. A message whose day has no
// partition cannot be stored, so this must run ahead of time.
func EnsurePartitionsJob(store PartitionStore, clk clock.Clock, daysAhead int, logger *slog.Logger) (func(context.Context) error, error) {
	if store == nil || daysAhead < 1 || daysAhead > 30 {
		return nil, apperr.New(apperr.KindInvalid, "jobs_config_invalid", "a partition store is required and days ahead must be 1 to 30")
	}
	if clk == nil {
		clk = clock.System{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context) error {
		created, err := store.EnsurePartitions(ctx, clk.Now(), daysAhead+1)
		if err != nil {
			return err
		}
		if created > 0 {
			logger.Info("created telemetry partitions", "count", created)
		}
		return nil
	}, nil
}

// RetentionJob returns the work function that drops raw telemetry partitions
// older than windowDays (whole UTC days; see timeseries.RawCutoff).
//
// Safety guard: it refuses to drop anything unless the aggregation job has
// already processed the hours before the cutoff (State key KeyLastClosedHour),
// so raw data is never deleted before it has been summarised. A refusal is
// reported as an error, which makes it visible.
func RetentionJob(store PartitionStore, state State, clk clock.Clock, windowDays int, logger *slog.Logger) (func(context.Context) error, error) {
	if store == nil || state == nil {
		return nil, apperr.New(apperr.KindInvalid, "jobs_config_invalid", "a partition store and a state store are required")
	}
	if err := timeseries.ValidateRawWindowDays(windowDays); err != nil {
		return nil, err
	}
	if clk == nil {
		clk = clock.System{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context) error {
		cutoff := timeseries.RawCutoff(clk.Now(), windowDays)

		closed, found, err := state.Get(ctx, KeyLastClosedHour)
		if err != nil {
			return err
		}
		if !found || closed.Before(cutoff) {
			return apperr.New(apperr.KindUnavailable, "retention_blocked",
				"raw data is not deleted because aggregation has not processed it yet")
		}

		dropped, err := store.DropPartitionsBefore(ctx, cutoff)
		if err != nil {
			return err
		}
		if dropped > 0 {
			logger.Info("dropped old telemetry partitions", "count", dropped, "before", cutoff.Format(time.RFC3339))
		}
		return nil
	}, nil
}

// DeadLetterPurgeJob returns the work function that deletes dead letters
// older than retention (at least 24 hours).
func DeadLetterPurgeJob(purger DeadLetterPurger, clk clock.Clock, retention time.Duration, logger *slog.Logger) (func(context.Context) error, error) {
	if purger == nil || retention < 24*time.Hour {
		return nil, apperr.New(apperr.KindInvalid, "jobs_config_invalid", "a purger is required and the retention must be at least 24 hours")
	}
	if clk == nil {
		clk = clock.System{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return func(ctx context.Context) error {
		deleted, err := purger.PurgeBefore(ctx, clk.Now().Add(-retention))
		if err != nil {
			return err
		}
		if deleted > 0 {
			logger.Info("deleted old dead letters", "count", deleted)
		}
		return nil
	}, nil
}
