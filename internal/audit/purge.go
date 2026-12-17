package audit

import (
	"context"
	"log/slog"
	"time"

	"github.com/zikriyonium/TGS/internal/jobs"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

// MinRetention is the shortest time audit events are kept.
const MinRetention = 30 * 24 * time.Hour

// PurgeJob returns the job that deletes audit events older than retention (at
// least 30 days) once a day.
func PurgeJob(p Purger, retention time.Duration, clk clock.Clock, logger *slog.Logger) (jobs.Job, error) {
	if p == nil || retention < MinRetention {
		return jobs.Job{}, apperr.New(apperr.KindInvalid, "audit_config_invalid", "a purger is required and the retention must be at least 30 days")
	}
	if clk == nil {
		clk = clock.System{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	return jobs.Job{
		Name:    "audit-purge",
		Every:   24 * time.Hour,
		Timeout: 5 * time.Minute,
		Run: func(ctx context.Context) error {
			deleted, err := p.PurgeBefore(ctx, clk.Now().Add(-retention))
			if err != nil {
				return err
			}
			if deleted > 0 {
				logger.InfoContext(ctx, "deleted old audit events", "count", deleted)
			}
			return nil
		},
	}, nil
}
