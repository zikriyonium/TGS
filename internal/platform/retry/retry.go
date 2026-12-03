// Package retry runs an operation with bounded exponential backoff and full
// jitter. Only errors classified as retryable (see apperr) are retried unless
// the caller supplies a different classifier.
package retry

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// Policy describes how often and how quickly an operation is retried.
type Policy struct {
	// MaxAttempts is the total number of calls, including the first one.
	MaxAttempts int

	// InitialDelay is the backoff ceiling before the second attempt.
	InitialDelay time.Duration

	// MaxDelay caps the backoff ceiling.
	MaxDelay time.Duration

	// Multiplier grows the backoff ceiling after every failed attempt.
	Multiplier float64
}

// Validate reports whether the policy is usable.
func (p Policy) Validate() error {
	switch {
	case p.MaxAttempts < 1:
		return apperr.New(apperr.KindInvalid, "retry_policy_invalid", "retry max attempts must be at least 1")
	case p.InitialDelay <= 0:
		return apperr.New(apperr.KindInvalid, "retry_policy_invalid", "retry initial delay must be greater than 0")
	case p.MaxDelay < p.InitialDelay:
		return apperr.New(apperr.KindInvalid, "retry_policy_invalid", "retry max delay must not be below the initial delay")
	case p.Multiplier < 1 || math.IsNaN(p.Multiplier) || math.IsInf(p.Multiplier, 0):
		return apperr.New(apperr.KindInvalid, "retry_policy_invalid", "retry multiplier must be a finite number of at least 1")
	}
	return nil
}

type options struct {
	sleep     func(ctx context.Context, d time.Duration) error
	rand      func() float64
	retryable func(err error) bool
}

// Option customises Do. Options exist mainly so tests can run without real
// sleeping or randomness.
type Option func(*options)

// WithSleep replaces the function used to wait between attempts.
func WithSleep(fn func(ctx context.Context, d time.Duration) error) Option {
	return func(o *options) {
		if fn != nil {
			o.sleep = fn
		}
	}
}

// WithRand replaces the jitter source. It must return values in [0, 1).
func WithRand(fn func() float64) Option {
	return func(o *options) {
		if fn != nil {
			o.rand = fn
		}
	}
}

// WithRetryable replaces the classifier that decides whether an error is
// worth retrying. The default is apperr.IsRetryable.
func WithRetryable(fn func(err error) bool) Option {
	return func(o *options) {
		if fn != nil {
			o.retryable = fn
		}
	}
}

// Do calls fn until it succeeds, returns a non-retryable error, the attempts
// are exhausted, or ctx ends. The last error from fn is returned unchanged
// when attempts are exhausted. If ctx ends first, the returned error wraps
// ctx.Err() so apperr.KindOf reports a timeout or cancellation.
func Do(ctx context.Context, p Policy, fn func(context.Context) error, opts ...Option) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if fn == nil {
		return apperr.New(apperr.KindInvalid, "retry_fn_nil", "retry function must not be nil")
	}

	o := options{sleep: sleepContext, rand: rand.Float64, retryable: apperr.IsRetryable}
	for _, opt := range opts {
		opt(&o)
	}

	var lastErr error
	for attempt := 1; attempt <= p.MaxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return interrupted(err, lastErr)
		}

		lastErr = fn(ctx)
		if lastErr == nil {
			return nil
		}
		if !o.retryable(lastErr) || attempt == p.MaxAttempts {
			return lastErr
		}

		wait := time.Duration(o.rand() * float64(ceiling(p, attempt)))
		if err := o.sleep(ctx, wait); err != nil {
			return interrupted(err, lastErr)
		}
	}
	return lastErr
}

// ceiling returns the maximum backoff before the next attempt, after the
// given 1-based attempt has failed.
func ceiling(p Policy, attempt int) time.Duration {
	d := float64(p.InitialDelay) * math.Pow(p.Multiplier, float64(attempt-1))
	if math.IsNaN(d) || math.IsInf(d, 0) || d > float64(p.MaxDelay) {
		return p.MaxDelay
	}
	return time.Duration(d)
}

func interrupted(ctxErr, lastErr error) error {
	if lastErr == nil {
		return ctxErr
	}
	return fmt.Errorf("%w (last error: %v)", ctxErr, lastErr)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
