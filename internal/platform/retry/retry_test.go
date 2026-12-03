package retry

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

var errDown = apperr.New(apperr.KindUnavailable, "down", "service down")

var testPolicy = Policy{MaxAttempts: 5, InitialDelay: 10 * time.Millisecond, MaxDelay: 35 * time.Millisecond, Multiplier: 2}

func recordSleeps(slept *[]time.Duration) Option {
	return WithSleep(func(_ context.Context, d time.Duration) error {
		*slept = append(*slept, d)
		return nil
	})
}

func TestDoSucceedsOnFirstTry(t *testing.T) {
	var slept []time.Duration
	calls := 0
	err := Do(context.Background(), testPolicy, func(context.Context) error {
		calls++
		return nil
	}, recordSleeps(&slept))
	if err != nil || calls != 1 || len(slept) != 0 {
		t.Fatalf("err=%v calls=%d sleeps=%v", err, calls, slept)
	}
}

func TestDoBackoffSequenceIsCapped(t *testing.T) {
	var slept []time.Duration
	calls := 0
	err := Do(context.Background(), testPolicy, func(context.Context) error {
		calls++
		return errDown
	}, recordSleeps(&slept), WithRand(func() float64 { return 1 }))

	if !errors.Is(err, errDown) {
		t.Fatalf("err = %v, want errDown", err)
	}
	if calls != 5 {
		t.Fatalf("calls = %d, want 5", calls)
	}
	want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 35 * time.Millisecond, 35 * time.Millisecond}
	if !slices.Equal(slept, want) {
		t.Fatalf("sleeps = %v, want %v", slept, want)
	}
}

func TestDoRetriesUntilSuccess(t *testing.T) {
	var slept []time.Duration
	calls := 0
	err := Do(context.Background(), testPolicy, func(context.Context) error {
		calls++
		if calls < 3 {
			return errDown
		}
		return nil
	}, recordSleeps(&slept))
	if err != nil || calls != 3 || len(slept) != 2 {
		t.Fatalf("err=%v calls=%d sleeps=%v", err, calls, slept)
	}
}

func TestDoStopsOnNonRetryableError(t *testing.T) {
	var slept []time.Duration
	calls := 0
	bad := apperr.New(apperr.KindInvalid, "bad", "bad input")
	err := Do(context.Background(), testPolicy, func(context.Context) error {
		calls++
		return bad
	}, recordSleeps(&slept))
	if !errors.Is(err, bad) || calls != 1 || len(slept) != 0 {
		t.Fatalf("err=%v calls=%d sleeps=%v", err, calls, slept)
	}
}

func TestDoJitterScalesDelay(t *testing.T) {
	var slept []time.Duration
	p := Policy{MaxAttempts: 2, InitialDelay: 10 * time.Millisecond, MaxDelay: 10 * time.Millisecond, Multiplier: 1}
	_ = Do(context.Background(), p, func(context.Context) error { return errDown },
		recordSleeps(&slept), WithRand(func() float64 { return 0.5 }))

	want := []time.Duration{5 * time.Millisecond}
	if !slices.Equal(slept, want) {
		t.Fatalf("sleeps = %v, want %v", slept, want)
	}
}

func TestDoSleepInterrupted(t *testing.T) {
	calls := 0
	err := Do(context.Background(), testPolicy, func(context.Context) error {
		calls++
		return errDown
	}, WithSleep(func(context.Context, time.Duration) error { return context.Canceled }))

	if apperr.KindOf(err) != apperr.KindCanceled {
		t.Fatalf("kind = %v, want canceled (err=%v)", apperr.KindOf(err), err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}

func TestDoContextCanceledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	calls := 0
	err := Do(ctx, testPolicy, func(context.Context) error {
		calls++
		return nil
	})
	if !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

func TestDoCustomRetryable(t *testing.T) {
	var slept []time.Duration
	p := Policy{MaxAttempts: 3, InitialDelay: time.Millisecond, MaxDelay: time.Millisecond, Multiplier: 1}
	calls := 0
	err := Do(context.Background(), p, func(context.Context) error {
		calls++
		return errors.New("plain failure")
	}, recordSleeps(&slept), WithRetryable(func(error) bool { return true }))
	if err == nil || calls != 3 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

func TestPolicyValidate(t *testing.T) {
	tests := []struct {
		name string
		p    Policy
		ok   bool
	}{
		{"valid", testPolicy, true},
		{"zero attempts", Policy{InitialDelay: time.Second, MaxDelay: time.Second, Multiplier: 2}, false},
		{"zero initial", Policy{MaxAttempts: 2, MaxDelay: time.Second, Multiplier: 2}, false},
		{"max below initial", Policy{MaxAttempts: 2, InitialDelay: time.Second, MaxDelay: time.Millisecond, Multiplier: 2}, false},
		{"multiplier below one", Policy{MaxAttempts: 2, InitialDelay: time.Second, MaxDelay: time.Second, Multiplier: 0.5}, false},
	}
	for _, tt := range tests {
		err := tt.p.Validate()
		if (err == nil) != tt.ok {
			t.Errorf("%s: Validate() = %v, want ok=%v", tt.name, err, tt.ok)
		}
	}
}
