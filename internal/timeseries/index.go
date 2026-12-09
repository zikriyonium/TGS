package timeseries

import (
	"context"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
)

// DeviceRange is the span of device time covered by the samples of one device
// that were received during some period.
type DeviceRange struct {
	Device devices.DeviceID
	From   time.Time
	To     time.Time
}

// SampleIndex answers the questions the aggregation job asks. Only samples
// with a synchronised clock take part: only those can be placed in a window.
type SampleIndex interface {
	// RecentDeviceRanges returns, per device and ordered by device ID, the
	// first and the last device time of the samples received at or after
	// receivedSince. It tells which windows have new or late data.
	RecentDeviceRanges(ctx context.Context, receivedSince time.Time) ([]DeviceRange, error)

	// DevicesWithSamples returns, ordered by ID, the devices that have a
	// sample with device time in [from, to).
	DevicesWithSamples(ctx context.Context, from, to time.Time) ([]devices.DeviceID, error)
}
