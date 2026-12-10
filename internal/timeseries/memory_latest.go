package timeseries

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// latestLookback is how far before receivedSince a device's newest record is
// looked for. Without it a late backlog record, received recently but older
// than the newest one, would be mistaken for the newest.
const latestLookback = time.Hour

// LatestSamplesSince returns, ordered by device ID, the newest record (by boot
// counter and sequence) of every device whose newest record was received at or
// after receivedSince.
func (m *MemoryStore) LatestSamplesSince(ctx context.Context, receivedSince time.Time) ([]telemetry.Sample, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	floor := receivedSince.Add(-latestLookback)
	latest := make(map[devices.DeviceID]telemetry.Sample)
	for _, s := range m.samples {
		if s.ReceivedAt.Before(floor) {
			continue
		}
		cur, ok := latest[s.Key.Device]
		if !ok || s.Key.Boot > cur.Key.Boot || (s.Key.Boot == cur.Key.Boot && s.Key.Seq > cur.Key.Seq) {
			latest[s.Key.Device] = s
		}
	}

	out := make([]telemetry.Sample, 0, len(latest))
	for _, s := range latest {
		if !s.ReceivedAt.Before(receivedSince) {
			out = append(out, s.Clone())
		}
	}
	slices.SortFunc(out, func(a, b telemetry.Sample) int {
		return strings.Compare(string(a.Key.Device), string(b.Key.Device))
	})
	return out, nil
}
