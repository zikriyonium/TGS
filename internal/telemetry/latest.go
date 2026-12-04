package telemetry

import (
	"sync"

	"github.com/zikriyonium/TGS/internal/devices"
)

// Outcome is the result of offering a sample to the live state.
type Outcome uint8

// Outcomes of LatestStore.Apply. The zero value is deliberately not a valid
// outcome so that an unset result is never mistaken for a success.
const (
	OutcomeInvalid Outcome = iota
	OutcomeApplied
	OutcomeDuplicate
	OutcomeStale
)

// String returns a stable name for the outcome.
func (o Outcome) String() string {
	switch o {
	case OutcomeApplied:
		return "applied"
	case OutcomeDuplicate:
		return "duplicate"
	case OutcomeStale:
		return "stale"
	default:
		return "invalid"
	}
}

// ApplyResult describes what Apply did.
type ApplyResult struct {
	// Outcome says whether the sample became the live state.
	Outcome Outcome

	// Missing is the number of records lost between the previous live sample
	// and this one. It is only meaningful when MissingKnown is true.
	Missing uint64

	// MissingKnown is true when the previous and new sample belong to the
	// same boot, so the gap can be counted. After a reboot the number of lost
	// records cannot be known.
	MissingKnown bool
}

// LatestStore keeps the newest sample of every device. It enforces the rule
// that an older sample never overwrites newer live state (original document,
// section 8.5): order is decided by (boot counter, sequence), never by the
// wall clock, so a device with a wrong clock cannot corrupt it.
//
// It is safe for concurrent use. Stored samples are copies.
type LatestStore struct {
	mu     sync.RWMutex
	latest map[devices.DeviceID]Sample
}

// NewLatestStore creates an empty LatestStore.
func NewLatestStore() *LatestStore {
	return &LatestStore{latest: make(map[devices.DeviceID]Sample)}
}

// Apply offers s to the live state. An invalid sample returns an error and
// changes nothing.
func (l *LatestStore) Apply(s Sample) (ApplyResult, error) {
	if err := s.Validate(); err != nil {
		return ApplyResult{}, err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	prev, ok := l.latest[s.Key.Device]
	if !ok {
		l.latest[s.Key.Device] = s.Clone()
		return ApplyResult{Outcome: OutcomeApplied}, nil
	}

	cmp, err := s.Key.Compare(prev.Key)
	if err != nil {
		return ApplyResult{}, err
	}
	switch {
	case cmp == 0:
		return ApplyResult{Outcome: OutcomeDuplicate}, nil
	case cmp < 0:
		return ApplyResult{Outcome: OutcomeStale}, nil
	}

	missing, known := MissingBetween(prev.Key, s.Key)
	l.latest[s.Key.Device] = s.Clone()
	return ApplyResult{Outcome: OutcomeApplied, Missing: missing, MissingKnown: known}, nil
}

// Get returns a copy of the newest sample of device.
func (l *LatestStore) Get(device devices.DeviceID) (Sample, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	s, ok := l.latest[device]
	if !ok {
		return Sample{}, false
	}
	return s.Clone(), true
}
