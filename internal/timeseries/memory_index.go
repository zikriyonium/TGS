package timeseries

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

var _ SampleIndex = (*MemoryStore)(nil)

// RecentDeviceRanges implements SampleIndex.
func (m *MemoryStore) RecentDeviceRanges(ctx context.Context, receivedSince time.Time) ([]DeviceRange, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	ranges := make(map[devices.DeviceID]*DeviceRange)
	for _, s := range m.samples {
		if !s.ClockSynced || s.ReceivedAt.Before(receivedSince) {
			continue
		}
		r, ok := ranges[s.Key.Device]
		if !ok {
			ranges[s.Key.Device] = &DeviceRange{Device: s.Key.Device, From: s.DeviceTime, To: s.DeviceTime}
			continue
		}
		if s.DeviceTime.Before(r.From) {
			r.From = s.DeviceTime
		}
		if s.DeviceTime.After(r.To) {
			r.To = s.DeviceTime
		}
	}

	out := make([]DeviceRange, 0, len(ranges))
	for _, r := range ranges {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b DeviceRange) int { return strings.Compare(string(a.Device), string(b.Device)) })
	return out, nil
}

// DevicesWithSamples implements SampleIndex.
func (m *MemoryStore) DevicesWithSamples(ctx context.Context, from, to time.Time) ([]devices.DeviceID, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !to.After(from) {
		return nil, apperr.New(apperr.KindInvalid, "time_range_invalid", "time range must end after it starts")
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	seen := make(map[devices.DeviceID]struct{})
	for _, s := range m.samples {
		if s.ClockSynced && !s.DeviceTime.Before(from) && s.DeviceTime.Before(to) {
			seen[s.Key.Device] = struct{}{}
		}
	}

	out := make([]devices.DeviceID, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b devices.DeviceID) int { return strings.Compare(string(a), string(b)) })
	return out, nil
}
