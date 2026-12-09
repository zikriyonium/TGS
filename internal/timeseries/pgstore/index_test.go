package pgstore

import (
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

func TestIndexAgainstPostgres(t *testing.T) {
	store, pool := newStore(t)
	dev1, dev2 := newDevice(t, pool), newDevice(t, pool)

	insert := func(s telemetry.Sample) {
		t.Helper()
		if _, err := store.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}
	insert(mkSample(dev1, 1, 1, jan10, 10))
	insert(mkSample(dev1, 1, 2, jan10.Add(15*time.Minute), 11))
	insert(mkSample(dev1, 1, 3, jan10.Add(30*time.Minute), 12))
	insert(mkSample(dev2, 1, 1, jan10.Add(3*time.Hour), 13))
	unsynced := mkSample(dev1, 1, 4, jan10.Add(10*time.Hour), 14)
	unsynced.ClockSynced = false
	insert(unsynced)

	ranges, err := store.RecentDeviceRanges(bg, jan10.Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	find := func(dev devices.DeviceID) (timeseries.DeviceRange, bool) {
		for _, r := range ranges {
			if r.Device == dev {
				return r, true
			}
		}
		return timeseries.DeviceRange{}, false
	}
	r1, ok1 := find(dev1)
	r2, ok2 := find(dev2)
	if !ok1 || !r1.From.Equal(jan10.Add(15*time.Minute)) || !r1.To.Equal(jan10.Add(30*time.Minute)) {
		t.Errorf("range of device 1 = %+v (found=%v); the early and the unsynchronised sample must not count", r1, ok1)
	}
	if !ok2 || !r2.From.Equal(jan10.Add(3*time.Hour)) || !r2.To.Equal(r2.From) {
		t.Errorf("range of device 2 = %+v (found=%v)", r2, ok2)
	}
	for i := 1; i < len(ranges); i++ {
		if ranges[i-1].Device >= ranges[i].Device {
			t.Fatalf("ranges must be ordered by device: %s before %s", ranges[i-1].Device, ranges[i].Device)
		}
	}

	contains := func(list []devices.DeviceID, dev devices.DeviceID) bool {
		for _, d := range list {
			if d == dev {
				return true
			}
		}
		return false
	}
	first, err := store.DevicesWithSamples(bg, jan10, jan10.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !contains(first, dev1) || contains(first, dev2) {
		t.Errorf("devices in the first hour = %v; want device 1 and not device 2", first)
	}
	later, err := store.DevicesWithSamples(bg, jan10.Add(3*time.Hour), jan10.Add(4*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !contains(later, dev2) || contains(later, dev1) {
		t.Errorf("devices in the fourth hour = %v; want device 2 and not device 1", later)
	}
	night, err := store.DevicesWithSamples(bg, jan10.Add(10*time.Hour), jan10.Add(11*time.Hour))
	if err != nil || contains(night, dev1) {
		t.Errorf("an unsynchronised sample must not count: %v, %v", night, err)
	}

	if _, err := store.DevicesWithSamples(bg, jan10, jan10); apperr.CodeOf(err) != "time_range_invalid" {
		t.Errorf("empty range error = %v", err)
	}
}
