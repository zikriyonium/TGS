package jobs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// start runs the runner in the background and stops it when the test ends.
func start(t *testing.T, r *Runner) (cancel context.CancelFunc, done <-chan struct{}) {
	t.Helper()
	ctx, cancelFn := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() {
		r.Run(ctx)
		close(finished)
	}()
	t.Cleanup(func() {
		cancelFn()
		<-finished
	})
	return cancelFn, finished
}

func newRunner(t *testing.T, locker Locker, jobs ...Job) *Runner {
	t.Helper()
	r, err := NewRunner(locker, nil, jobs...)
	if err != nil {
		t.Fatalf("NewRunner() error = %v", err)
	}
	return r
}

func TestRunnerRunsJobsPeriodically(t *testing.T) {
	var count atomic.Int64
	r := newRunner(t, nil, Job{Name: "tick", Every: 10 * time.Millisecond, Run: func(context.Context) error {
		count.Add(1)
		return nil
	}})
	cancel, done := start(t, r)

	eventually(t, "three runs", func() bool { return count.Load() >= 3 })
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run must return after the context ends")
	}
	if s := r.Stats()["tick"]; s.Runs < 3 || s.Failures != 0 || s.LastError != "" {
		t.Fatalf("stats = %+v", s)
	}
}

func TestRunAtStartRunsImmediately(t *testing.T) {
	var count atomic.Int64
	r := newRunner(t, nil, Job{Name: "once", Every: time.Hour, RunAtStart: true, Run: func(context.Context) error {
		count.Add(1)
		return nil
	}})
	start(t, r)

	eventually(t, "the first run", func() bool { return count.Load() == 1 })
	time.Sleep(50 * time.Millisecond)
	if count.Load() != 1 {
		t.Fatalf("a job with a one-hour interval must not run again, count = %d", count.Load())
	}
}

func TestNoRunAtStartWaitsForTheInterval(t *testing.T) {
	var count atomic.Int64
	r := newRunner(t, nil, Job{Name: "later", Every: time.Hour, Run: func(context.Context) error {
		count.Add(1)
		return nil
	}})
	start(t, r)

	time.Sleep(50 * time.Millisecond)
	if count.Load() != 0 {
		t.Fatalf("the job must not run before its first interval, count = %d", count.Load())
	}
}

func TestFailuresAndPanicsDoNotStopTheRunner(t *testing.T) {
	var panics, healthy atomic.Int64
	r := newRunner(t, nil,
		Job{Name: "fails", Every: 5 * time.Millisecond, Run: func(context.Context) error {
			return apperr.New(apperr.KindUnavailable, "down", "dependency down")
		}},
		Job{Name: "panics", Every: 5 * time.Millisecond, Run: func(context.Context) error {
			if panics.Add(1) == 1 {
				panic("kaboom")
			}
			return nil
		}},
		Job{Name: "healthy", Every: 5 * time.Millisecond, Run: func(context.Context) error {
			healthy.Add(1)
			return nil
		}},
	)
	start(t, r)

	eventually(t, "every job to run several times", func() bool {
		stats := r.Stats()
		return stats["fails"].Failures >= 2 && stats["panics"].Runs >= 3 && healthy.Load() >= 3
	})

	stats := r.Stats()
	if stats["fails"].LastError == "" {
		t.Error("a failing job must record its last error")
	}
	if stats["panics"].Failures != 1 {
		t.Errorf("the panic must count as exactly one failure, got %d", stats["panics"].Failures)
	}
	if stats["healthy"].Failures != 0 {
		t.Errorf("a healthy job must have no failures, got %d", stats["healthy"].Failures)
	}
}

func TestTimeoutCancelsTheRun(t *testing.T) {
	r := newRunner(t, nil, Job{Name: "slow", Every: 10 * time.Millisecond, Timeout: 20 * time.Millisecond, Run: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}})
	start(t, r)

	eventually(t, "two timeouts", func() bool { return r.Stats()["slow"].Failures >= 2 })
}

func TestRunsNeverOverlap(t *testing.T) {
	var running, maxRunning, runs atomic.Int64
	r := newRunner(t, nil, Job{Name: "sleepy", Every: 2 * time.Millisecond, Run: func(context.Context) error {
		now := running.Add(1)
		for {
			current := maxRunning.Load()
			if now <= current || maxRunning.CompareAndSwap(current, now) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		runs.Add(1)
		return nil
	}})
	start(t, r)

	eventually(t, "three runs", func() bool { return runs.Load() >= 3 })
	if maxRunning.Load() != 1 {
		t.Fatalf("a job must never run twice at the same time, saw %d", maxRunning.Load())
	}
}

func TestLockerPreventsDuplicateRuns(t *testing.T) {
	locker := NewMemoryLocker()
	release, ok, err := locker.TryLock(context.Background(), "shared")
	if err != nil || !ok {
		t.Fatalf("TryLock() = %v, %v", ok, err)
	}

	var count atomic.Int64
	r := newRunner(t, locker, Job{Name: "shared", Every: 5 * time.Millisecond, Run: func(context.Context) error {
		count.Add(1)
		return nil
	}})
	start(t, r)

	eventually(t, "two skipped runs", func() bool { return r.Stats()["shared"].Skipped >= 2 })
	if count.Load() != 0 {
		t.Fatalf("the job ran %d times although another instance held the lock", count.Load())
	}

	release()
	eventually(t, "the job to run once the lock is free", func() bool { return count.Load() >= 1 })
	if r.Stats()["shared"].Failures != 0 {
		t.Fatal("skipped runs are not failures")
	}
}

type errLocker struct{}

func (errLocker) TryLock(context.Context, string) (func(), bool, error) {
	return nil, false, apperr.New(apperr.KindUnavailable, "lock_down", "lock service down")
}

func TestLockerErrorCountsAsAFailure(t *testing.T) {
	r := newRunner(t, errLocker{}, Job{Name: "j", Every: 5 * time.Millisecond, Run: func(context.Context) error { return nil }})
	start(t, r)

	eventually(t, "two failures", func() bool { return r.Stats()["j"].Failures >= 2 })
}

func TestRunWaitsForRunsInProgress(t *testing.T) {
	started := make(chan struct{})
	var finished atomic.Bool
	r := newRunner(t, nil, Job{Name: "long", Every: time.Hour, RunAtStart: true, Run: func(context.Context) error {
		close(started)
		time.Sleep(100 * time.Millisecond)
		finished.Store(true)
		return nil
	}})
	cancel, done := start(t, r)

	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return")
	}
	if !finished.Load() {
		t.Fatal("Run must wait for the run in progress to finish")
	}
}

func TestShutdownInterruptionIsNotAFailure(t *testing.T) {
	started := make(chan struct{})
	r := newRunner(t, nil, Job{Name: "interrupted", Every: time.Hour, RunAtStart: true, Run: func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}})
	cancel, done := start(t, r)

	<-started
	cancel()
	<-done
	if s := r.Stats()["interrupted"]; s.Failures != 0 || s.Runs != 1 {
		t.Fatalf("stats = %+v; an interruption by shutdown is not a failure", s)
	}
}

func TestNewRunnerValidation(t *testing.T) {
	ok := func(context.Context) error { return nil }
	tests := []struct {
		name string
		jobs []Job
	}{
		{"no jobs", nil},
		{"empty name", []Job{{Every: time.Second, Run: ok}}},
		{"long name", []Job{{Name: string(make([]byte, 65)), Every: time.Second, Run: ok}}},
		{"no interval", []Job{{Name: "a", Run: ok}}},
		{"negative interval", []Job{{Name: "a", Every: -time.Second, Run: ok}}},
		{"negative timeout", []Job{{Name: "a", Every: time.Second, Timeout: -time.Second, Run: ok}}},
		{"no function", []Job{{Name: "a", Every: time.Second}}},
		{"duplicate name", []Job{{Name: "a", Every: time.Second, Run: ok}, {Name: "a", Every: time.Second, Run: ok}}},
	}
	for _, tt := range tests {
		if _, err := NewRunner(nil, nil, tt.jobs...); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid", tt.name, err)
		}
	}
	if _, err := NewRunner(nil, nil, Job{Name: "fine", Every: time.Second, Run: ok}); err != nil {
		t.Errorf("a valid job was rejected: %v", err)
	}
}

func TestSafeRunRecoversPanics(t *testing.T) {
	err := safeRun(context.Background(), func(context.Context) error { panic("boom") })
	if apperr.CodeOf(err) != "job_panic" {
		t.Fatalf("err = %v, want job_panic", err)
	}
	if err := safeRun(context.Background(), func(context.Context) error { return errors.New("plain") }); err == nil {
		t.Fatal("an ordinary error must be returned")
	}
}
