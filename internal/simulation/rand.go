// Package simulation simulates a fleet of TANZIL towers and gateways: virtual
// ESP32-S3 stations that sample sensors, keep a local backlog during outages,
// reboot, drift, fail and deliver messages that are late, duplicated or out of
// order. Everything is deterministic: a scenario with the same seed always
// produces exactly the same data, so a failing test can be reproduced.
//
// All samples are marked Simulated so they can never be mistaken for real data.
package simulation

import (
	"hash/fnv"
	"time"
)

// Rand is a small deterministic pseudo-random generator (splitmix64). It is
// used instead of math/rand so that a seed gives the same data on every Go
// version and platform.
type Rand struct {
	state uint64
}

// NewRand creates a generator from seed.
func NewRand(seed uint64) *Rand {
	return &Rand{state: seed}
}

func mix(z uint64) uint64 {
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

// Uint64 returns the next 64 random bits.
func (r *Rand) Uint64() uint64 {
	r.state += 0x9e3779b97f4a7c15
	return mix(r.state)
}

// Float64 returns a value in [0, 1).
func (r *Rand) Float64() float64 {
	return float64(r.Uint64()>>11) / (1 << 53)
}

// Chance reports true with probability p. Chance(0) is always false and
// Chance(1) is always true.
func (r *Rand) Chance(p float64) bool {
	return r.Float64() < p
}

// Duration returns a duration in [0, limit). A non-positive limit gives 0.
func (r *Rand) Duration(limit time.Duration) time.Duration {
	if limit <= 0 {
		return 0
	}
	return time.Duration(r.Float64() * float64(limit))
}

// hashUnit returns a deterministic value in [0, 1) for the pair (seed, n).
func hashUnit(seed, n uint64) float64 {
	return float64(mix(seed^mix(n))>>11) / (1 << 53)
}

func fnv64(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}
