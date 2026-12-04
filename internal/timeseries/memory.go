package timeseries

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// MemoryStore is an in-memory Store for tests and the simulator. Queries scan
// every stored record, so it is not meant for large data sets.
type MemoryStore struct {
	mu         sync.RWMutex
	samples    map[telemetry.RecordKey]telemetry.Sample
	aggregates map[aggKey]telemetry.Aggregate
}

type aggKey struct {
	device devices.DeviceID
	gran   Granularity
	start  int64
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore creates an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		samples:    make(map[telemetry.RecordKey]telemetry.Sample),
		aggregates: make(map[aggKey]telemetry.Aggregate),
	}
}

// InsertSample stores s unless its key is already stored.
func (m *MemoryStore) InsertSample(ctx context.Context, s telemetry.Sample) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := ValidateSampleForStorage(s); err != nil {
		return false, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if _, exists := m.samples[s.Key]; exists {
		return false, nil
	}
	m.samples[s.Key] = s.Clone()
	return true, nil
}

// SyncedSamples returns the synchronised samples of device in [from, to).
func (m *MemoryStore) SyncedSamples(ctx context.Context, device devices.DeviceID, from, to time.Time, limit int) ([]telemetry.Sample, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if err := checkRange(device, from, to); err != nil {
		return nil, false, err
	}
	if limit < 1 {
		return nil, false, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be at least 1")
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	var matches []telemetry.Sample
	for _, s := range m.samples {
		if s.Key.Device != device || !s.ClockSynced {
			continue
		}
		if s.DeviceTime.Before(from) || !s.DeviceTime.Before(to) {
			continue
		}
		matches = append(matches, s)
	}
	slices.SortFunc(matches, compareSamples)

	truncated := len(matches) > limit
	if truncated {
		matches = matches[:limit]
	}
	out := make([]telemetry.Sample, len(matches))
	for i, s := range matches {
		out[i] = s.Clone()
	}
	return out, truncated, nil
}

// PutAggregate stores or replaces an aggregate.
func (m *MemoryStore) PutAggregate(ctx context.Context, g Granularity, a telemetry.Aggregate) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateAggregate(g, a); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.aggregates[aggKey{device: a.Device, gran: g, start: a.Start.UnixNano()}] = cloneAggregate(a)
	return nil
}

// Aggregates returns the aggregates whose window starts in [from, to).
func (m *MemoryStore) Aggregates(ctx context.Context, device devices.DeviceID, g Granularity, from, to time.Time) ([]telemetry.Aggregate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !g.Valid() {
		return nil, apperr.New(apperr.KindInvalid, "granularity_invalid", "granularity must be hour or day")
	}
	if err := checkRange(device, from, to); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	var out []telemetry.Aggregate
	for k, a := range m.aggregates {
		if k.device != device || k.gran != g {
			continue
		}
		if a.Start.Before(from) || !a.Start.Before(to) {
			continue
		}
		out = append(out, cloneAggregate(a))
	}
	slices.SortFunc(out, func(x, y telemetry.Aggregate) int { return x.Start.Compare(y.Start) })
	return out, nil
}

// PurgeSamplesBefore deletes samples received before cutoff.
func (m *MemoryStore) PurgeSamplesBefore(ctx context.Context, cutoff time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	deleted := 0
	for key, s := range m.samples {
		if s.ReceivedAt.Before(cutoff) {
			delete(m.samples, key)
			deleted++
		}
	}
	return deleted, nil
}

func checkRange(device devices.DeviceID, from, to time.Time) error {
	if err := device.Validate(); err != nil {
		return err
	}
	if !to.After(from) {
		return apperr.New(apperr.KindInvalid, "time_range_invalid", "time range must end after it starts")
	}
	return nil
}

func compareSamples(x, y telemetry.Sample) int {
	if c := x.DeviceTime.Compare(y.DeviceTime); c != 0 {
		return c
	}
	c, _ := x.Key.Compare(y.Key)
	return c
}

func cloneAggregate(a telemetry.Aggregate) telemetry.Aggregate {
	c := a
	c.Metrics = maps.Clone(a.Metrics)
	c.CalibrationVersions = slices.Clone(a.CalibrationVersions)
	return c
}
