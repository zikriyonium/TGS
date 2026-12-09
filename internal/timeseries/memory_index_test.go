package timeseries

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func indexFixture(t *testing.T) *MemoryStore {
	t.Helper()
	store := NewMemoryStore()
	insert := func(dev devices.DeviceID, seq uint64, at time.Time, synced bool) {
		t.Helper()
		s := makeSample(dev, seq, at, 20)
		s.ClockSynced = synced
		if _, err := store.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}
	insert(tsDevice, 1, hourStart, true)
	insert(tsDevice, 2, hourStart.Add(15*time.Minute), true)
	insert(tsDevice, 3, hourStart.Add(30*time.Minute), true)
	insert(tsOther, 1, hourStart.Add(2*time.Hour), true)
	insert(tsDevice, 4, hourStart.Add(5*time.Hour), false)
	return store
}

func TestRecentDeviceRanges(t *testing.T) {
	store := indexFixture(t)

	got, err := store.RecentDeviceRanges(bg, hourStart.Add(10*time.Minute))
	if err != nil || len(got) != 2 {
		t.Fatalf("RecentDeviceRanges() = %+v, %v; want 2 devices", got, err)
	}
	first, second := got[0], got[1]
	if first.Device != tsDevice || !first.From.Equal(hourStart.Add(15*time.Minute)) || !first.To.Equal(hourStart.Add(30*time.Minute)) {
		t.Errorf("first range = %+v; the sample received before the cutoff and the unsynchronised one must not count", first)
	}
	if second.Device != tsOther || !second.From.Equal(hourStart.Add(2*time.Hour)) || !second.To.Equal(second.From) {
		t.Errorf("second range = %+v", second)
	}

	none, err := store.RecentDeviceRanges(bg, hourStart.Add(24*time.Hour))
	if err != nil || len(none) != 0 {
		t.Fatalf("nothing was received that late: %+v, %v", none, err)
	}
}

func TestDevicesWithSamples(t *testing.T) {
	store := indexFixture(t)

	check := func(from, to time.Time, want ...devices.DeviceID) {
		t.Helper()
		got, err := store.DevicesWithSamples(bg, from, to)
		if err != nil || len(got) != len(want) {
			t.Fatalf("DevicesWithSamples(%v, %v) = %v, %v; want %v", from, to, got, err, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("DevicesWithSamples(%v, %v) = %v; want %v", from, to, got, want)
			}
		}
	}

	check(hourStart, hourStart.Add(time.Hour), tsDevice)
	check(hourStart.Add(2*time.Hour), hourStart.Add(3*time.Hour), tsOther)
	check(hourStart, hourStart.Add(3*time.Hour), tsDevice, tsOther)
	check(hourStart.Add(5*time.Hour), hourStart.Add(6*time.Hour))
	check(hourStart.Add(30*time.Minute), hourStart.Add(31*time.Minute), tsDevice)
	check(hourStart.Add(31*time.Minute), hourStart.Add(time.Hour))
}

func TestIndexValidationAndCancellation(t *testing.T) {
	store := indexFixture(t)

	if _, err := store.DevicesWithSamples(bg, hourStart, hourStart); apperr.CodeOf(err) != "time_range_invalid" {
		t.Errorf("empty range error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.RecentDeviceRanges(ctx, hourStart); !errors.Is(err, context.Canceled) {
		t.Errorf("RecentDeviceRanges() error = %v", err)
	}
	if _, err := store.DevicesWithSamples(ctx, hourStart, hourStart.Add(time.Hour)); !errors.Is(err, context.Canceled) {
		t.Errorf("DevicesWithSamples() error = %v", err)
	}
}
