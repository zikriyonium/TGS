package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

var errSkipped = errors.New("job skipped: another instance holds the lock")

// Job is a piece of work that runs repeatedly.
type Job struct {
	// Name identifies the job in logs, statistics and locks. It must be
	// unique within a Runner.
	Name string

	// Every is the time between the end of one run and the start of the next.
	Every time.Duration

	// Timeout bounds one run. Zero selects Every.
	Timeout time.Duration

	// RunAtStart runs the job once as soon as the runner starts.
	RunAtStart bool

	// Run does the work. It must honour its context and be safe to repeat.
	Run func(ctx context.Context) error
}

// JobStats describes what a job has done so far.
type JobStats struct {
	// Runs counts executed runs, failed ones included.
	Runs int64

	// Failures counts runs that returned an error, panicked or timed out.
	Failures int64

	// Skipped counts runs that did not happen because another instance
	// held the lock.
	Skipped int64

	// LastError is the text of the most recent error, empty after a success.
	LastError string

	// LastFinished is when the last run or skip ended.
	LastFinished time.Time

	// LastDuration is how long the last run took.
	LastDuration time.Duration
}

// Runner runs jobs on their schedule until its context ends.
type Runner struct {
	jobs   []Job
	locker Locker
	log    *slog.Logger

	mu    sync.Mutex
	stats map[string]*JobStats
}

// NewRunner creates a Runner. A nil locker runs every job in every instance;
// a nil logger uses slog.Default().
func NewRunner(locker Locker, logger *slog.Logger, jobs ...Job) (*Runner, error) {
	if len(jobs) == 0 {
		return nil, apperr.New(apperr.KindInvalid, "jobs_config_invalid", "at least one job is required")
	}
	if logger == nil {
		logger = slog.Default()
	}

	checked := make([]Job, 0, len(jobs))
	seen := make(map[string]bool, len(jobs))
	stats := make(map[string]*JobStats, len(jobs))
	for _, j := range jobs {
		switch {
		case j.Name == "" || len(j.Name) > 64:
			return nil, apperr.New(apperr.KindInvalid, "jobs_config_invalid", "job name must be 1 to 64 characters")
		case seen[j.Name]:
			return nil, apperr.New(apperr.KindInvalid, "jobs_config_invalid", fmt.Sprintf("job %q appears twice", j.Name))
		case j.Every <= 0:
			return nil, apperr.New(apperr.KindInvalid, "jobs_config_invalid", fmt.Sprintf("job %q needs a positive interval", j.Name))
		case j.Timeout < 0:
			return nil, apperr.New(apperr.KindInvalid, "jobs_config_invalid", fmt.Sprintf("job %q has a negative timeout", j.Name))
		case j.Run == nil:
			return nil, apperr.New(apperr.KindInvalid, "jobs_config_invalid", fmt.Sprintf("job %q has no function", j.Name))
		}
		if j.Timeout == 0 {
			j.Timeout = j.Every
		}
		seen[j.Name] = true
		stats[j.Name] = &JobStats{}
		checked = append(checked, j)
	}
	return &Runner{jobs: checked, locker: locker, log: logger, stats: stats}, nil
}

// Run starts every job and blocks until ctx ends and the runs in progress
// have finished.
func (r *Runner) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, j := range r.jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.loop(ctx, j)
		}()
	}
	wg.Wait()
}

// Stats returns a copy of the statistics of every job, by name.
func (r *Runner) Stats() map[string]JobStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]JobStats, len(r.stats))
	for name, s := range r.stats {
		out[name] = *s
	}
	return out
}

func (r *Runner) loop(ctx context.Context, j Job) {
	if j.RunAtStart && ctx.Err() == nil {
		r.runOnce(ctx, j)
	}

	timer := time.NewTimer(j.Every)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			r.runOnce(ctx, j)
			timer.Reset(j.Every)
		}
	}
}

func (r *Runner) runOnce(ctx context.Context, j Job) {
	started := time.Now()
	err := r.execute(ctx, j)
	finished := time.Now()
	shuttingDown := ctx.Err() != nil && errors.Is(err, context.Canceled)

	r.mu.Lock()
	s := r.stats[j.Name]
	s.LastFinished = finished.UTC()
	s.LastDuration = finished.Sub(started)
	switch {
	case errors.Is(err, errSkipped):
		s.Skipped++
	case err == nil:
		s.Runs++
		s.LastError = ""
	case shuttingDown:
		s.Runs++
	default:
		s.Runs++
		s.Failures++
		s.LastError = truncate(err.Error(), 200)
	}
	r.mu.Unlock()

	switch {
	case err == nil || errors.Is(err, errSkipped):
	case shuttingDown:
		r.log.Info("job interrupted by shutdown", "job", j.Name)
	default:
		r.log.Error("job failed", "job", j.Name, "error", err)
	}
}

func (r *Runner) execute(ctx context.Context, j Job) error {
	if r.locker != nil {
		release, acquired, err := r.locker.TryLock(ctx, j.Name)
		if err != nil {
			return err
		}
		if !acquired {
			return errSkipped
		}
		defer release()
	}

	runCtx, cancel := context.WithTimeout(ctx, j.Timeout)
	defer cancel()
	return safeRun(runCtx, j.Run)
}

func safeRun(ctx context.Context, fn func(context.Context) error) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = apperr.New(apperr.KindInternal, "job_panic", fmt.Sprintf("job panicked: %v", rec))
		}
	}()
	return fn(ctx)
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit]
}
