// Package ratelimit provides a keyed token-bucket rate limiter with bounded
// memory, intended for abuse control (per device, per client, per API key).
package ratelimit

import (
	"math"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

const (
	defaultMaxKeys = 100000
	defaultIdleTTL = 10 * time.Minute
)

// Config configures a Limiter.
type Config struct {
	Rate    float64
	Burst   int
	MaxKeys int
	IdleTTL time.Duration
}

// Limiter is a set of independent token buckets, one per key. It is safe for
// concurrent use.
//
// Memory is bounded: buckets idle for IdleTTL are removed, and when MaxKeys
// buckets exist new keys are denied (fail closed) until space frees up. This
// protects the process from a flood of unique keys.
type Limiter struct {
	mu        sync.Mutex
	clk       clock.Clock
	rate      float64
	burst     float64
	maxKeys   int
	idleTTL   time.Duration
	buckets   map[string]*bucket
	lastSweep time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

// New creates a Limiter. Rate is tokens per second, Burst is the bucket size.
// MaxKeys and IdleTTL default to 100000 and 10 minutes when zero. IdleTTL must
// be at least the time needed to refill a full bucket, otherwise cleaning an
// idle bucket would hand out extra tokens. A nil clk uses the system clock.
func New(cfg Config, clk clock.Clock) (*Limiter, error) {
	if clk == nil {
		clk = clock.System{}
	}
	if cfg.MaxKeys == 0 {
		cfg.MaxKeys = defaultMaxKeys
	}
	if cfg.IdleTTL == 0 {
		cfg.IdleTTL = defaultIdleTTL
	}

	switch {
	case cfg.Rate <= 0 || math.IsNaN(cfg.Rate) || math.IsInf(cfg.Rate, 0):
		return nil, apperr.New(apperr.KindInvalid, "ratelimit_config_invalid", "rate must be a finite number greater than 0")
	case cfg.Burst < 1:
		return nil, apperr.New(apperr.KindInvalid, "ratelimit_config_invalid", "burst must be at least 1")
	case cfg.MaxKeys < 1:
		return nil, apperr.New(apperr.KindInvalid, "ratelimit_config_invalid", "max keys must be at least 1")
	case cfg.IdleTTL < 0:
		return nil, apperr.New(apperr.KindInvalid, "ratelimit_config_invalid", "idle TTL must not be negative")
	}

	refill := time.Duration(float64(cfg.Burst) / cfg.Rate * float64(time.Second))
	if cfg.IdleTTL < refill {
		return nil, apperr.New(apperr.KindInvalid, "ratelimit_config_invalid", "idle TTL must be at least the time to refill a full bucket")
	}

	return &Limiter{
		clk:       clk,
		rate:      cfg.Rate,
		burst:     float64(cfg.Burst),
		maxKeys:   cfg.MaxKeys,
		idleTTL:   cfg.IdleTTL,
		buckets:   make(map[string]*bucket),
		lastSweep: clk.Now(),
	}, nil
}

// Allow consumes one token for key. When it returns false, the second value
// is how long the caller should wait before trying again.
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.clk.Now()
	if now.Sub(l.lastSweep) >= l.idleTTL {
		l.sweep(now)
	}

	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= l.maxKeys {
			if now.Sub(l.lastSweep) >= time.Second {
				l.sweep(now)
			}
			if len(l.buckets) >= l.maxKeys {
				return false, time.Second
			}
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	} else if elapsed := now.Sub(b.last); elapsed > 0 {
		b.tokens = math.Min(l.burst, b.tokens+elapsed.Seconds()*l.rate)
		b.last = now
	}

	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := (1 - b.tokens) / l.rate
	return false, time.Duration(math.Ceil(wait * float64(time.Second)))
}

func (l *Limiter) sweep(now time.Time) {
	for key, b := range l.buckets {
		if now.Sub(b.last) >= l.idleTTL {
			delete(l.buckets, key)
		}
	}
	l.lastSweep = now
}
