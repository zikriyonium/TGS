package ratelimit

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

func newFake() *clock.Fake {
	return clock.NewFake(time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC))
}

func mustNew(t *testing.T, cfg Config, clk clock.Clock) *Limiter {
	t.Helper()
	l, err := New(cfg, clk)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return l
}

func TestBurstThenDeny(t *testing.T) {
	l := mustNew(t, Config{Rate: 1, Burst: 3}, newFake())
	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow("k"); !ok {
			t.Fatalf("request %d should be allowed", i)
		}
	}
	ok, wait := l.Allow("k")
	if ok || wait != time.Second {
		t.Fatalf("Allow() = %v, %v; want false, 1s", ok, wait)
	}
}

func TestRetryAfterReflectsRate(t *testing.T) {
	l := mustNew(t, Config{Rate: 2, Burst: 1}, newFake())
	if ok, _ := l.Allow("k"); !ok {
		t.Fatal("first request should be allowed")
	}
	ok, wait := l.Allow("k")
	if ok || wait != 500*time.Millisecond {
		t.Fatalf("Allow() = %v, %v; want false, 500ms", ok, wait)
	}
}

func TestRefillOverTime(t *testing.T) {
	clk := newFake()
	l := mustNew(t, Config{Rate: 1, Burst: 3}, clk)
	for i := 0; i < 3; i++ {
		l.Allow("k")
	}
	if ok, _ := l.Allow("k"); ok {
		t.Fatal("bucket should be empty")
	}

	clk.Advance(time.Second)
	if ok, _ := l.Allow("k"); !ok {
		t.Fatal("one token should have refilled after 1s")
	}
	if ok, _ := l.Allow("k"); ok {
		t.Fatal("only one token should have refilled")
	}
}

func TestRefillIsCappedAtBurst(t *testing.T) {
	clk := newFake()
	l := mustNew(t, Config{Rate: 1, Burst: 3}, clk)
	for i := 0; i < 3; i++ {
		l.Allow("k")
	}

	clk.Advance(time.Hour)
	allowed := 0
	for i := 0; i < 10; i++ {
		if ok, _ := l.Allow("k"); ok {
			allowed++
		}
	}
	if allowed != 3 {
		t.Fatalf("allowed = %d after long idle, want burst of 3", allowed)
	}
}

func TestKeysAreIndependent(t *testing.T) {
	l := mustNew(t, Config{Rate: 1, Burst: 1}, newFake())
	if ok, _ := l.Allow("a"); !ok {
		t.Fatal("a should be allowed")
	}
	if ok, _ := l.Allow("a"); ok {
		t.Fatal("a should be limited")
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Fatal("b must not be affected by a")
	}
}

func TestMaxKeysFailsClosedThenRecovers(t *testing.T) {
	clk := newFake()
	l := mustNew(t, Config{Rate: 1, Burst: 1, MaxKeys: 2, IdleTTL: 5 * time.Second}, clk)

	if ok, _ := l.Allow("k1"); !ok {
		t.Fatal("k1 should be allowed")
	}
	if ok, _ := l.Allow("k2"); !ok {
		t.Fatal("k2 should be allowed")
	}
	ok, wait := l.Allow("k3")
	if ok || wait != time.Second {
		t.Fatalf("k3 Allow() = %v, %v; want false, 1s while the key table is full", ok, wait)
	}

	clk.Advance(6 * time.Second)
	if ok, _ := l.Allow("k3"); !ok {
		t.Fatal("k3 should be allowed after idle buckets were cleaned")
	}
}

func TestConcurrentUseNeverExceedsBurst(t *testing.T) {
	l := mustNew(t, Config{Rate: 1, Burst: 5}, newFake())

	var allowed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := l.Allow("shared"); ok {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()

	if allowed.Load() != 5 {
		t.Fatalf("allowed = %d, want exactly the burst of 5", allowed.Load())
	}
}

func TestNewValidation(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		ok   bool
	}{
		{"valid", Config{Rate: 1, Burst: 1}, true},
		{"zero rate", Config{Rate: 0, Burst: 1}, false},
		{"zero burst", Config{Rate: 1, Burst: 0}, false},
		{"negative max keys", Config{Rate: 1, Burst: 1, MaxKeys: -1}, false},
		{"idle ttl shorter than refill", Config{Rate: 1, Burst: 10, IdleTTL: time.Second}, false},
	}
	for _, tt := range tests {
		_, err := New(tt.cfg, newFake())
		if (err == nil) != tt.ok {
			t.Errorf("%s: New() error = %v, want ok=%v", tt.name, err, tt.ok)
		}
		if err != nil && apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: kind = %v, want invalid", tt.name, apperr.KindOf(err))
		}
	}
}
