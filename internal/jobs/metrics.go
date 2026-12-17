package jobs

import "github.com/zikriyonium/TGS/internal/platform/metrics"

// RegisterMetrics registers what the runner knows about every job: how often
// it ran, failed and was skipped, how long the last run took and when it
// ended.
func RegisterMetrics(reg *metrics.Registry, r *Runner) error {
	define := func(name, help string, typ metrics.Type, value func(JobStats) float64) error {
		return reg.NewFuncVec(name, help, typ, []string{"job"}, func() []metrics.FuncSample {
			stats := r.Stats()
			out := make([]metrics.FuncSample, 0, len(stats))
			for job, s := range stats {
				out = append(out, metrics.FuncSample{Values: []string{job}, Value: value(s)})
			}
			return out
		})
	}

	if err := define("tgs_job_runs_total", "Runs of a background job, failed ones included.", metrics.TypeCounter,
		func(s JobStats) float64 { return float64(s.Runs) }); err != nil {
		return err
	}
	if err := define("tgs_job_failures_total", "Runs of a background job that failed.", metrics.TypeCounter,
		func(s JobStats) float64 { return float64(s.Failures) }); err != nil {
		return err
	}
	if err := define("tgs_job_skipped_total", "Runs that did not happen because another instance held the lock.", metrics.TypeCounter,
		func(s JobStats) float64 { return float64(s.Skipped) }); err != nil {
		return err
	}
	if err := define("tgs_job_last_duration_seconds", "How long the last run of a background job took.", metrics.TypeGauge,
		func(s JobStats) float64 { return s.LastDuration.Seconds() }); err != nil {
		return err
	}
	return define("tgs_job_last_finished_timestamp_seconds", "When the last run of a background job ended, in seconds since 1970 (0: never).", metrics.TypeGauge,
		func(s JobStats) float64 {
			if s.LastFinished.IsZero() {
				return 0
			}
			return float64(s.LastFinished.Unix())
		})
}
