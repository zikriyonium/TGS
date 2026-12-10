package pgstore

import (
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

func TestLatestSamplesSinceAgainstPostgres(t *testing.T) {
	store, pool := newStore(t)
	dev1, dev2, dev3 := newDevice(t, pool), newDevice(t, pool), newDevice(t, pool)

	insert := func(s telemetry.Sample) {
		t.Helper()
		if _, err := store.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}
	insert(mkSample(dev1, 1, 5, jan10, 10))
	insert(mkSample(dev1, 2, 1, jan10.Add(time.Minute), 20))
	insert(mkSample(dev2, 1, 1, jan10.Add(2*time.Hour), 30))

	// dev3: its newest record (sequence 10) is old; a backlog record with a
	// lower sequence arrives later.
	insert(mkSample(dev3, 1, 10, jan10, 40))
	insert(mkSample(dev3, 1, 5, jan10.Add(30*time.Minute), 50))

	find := func(list []telemetry.Sample, dev devices.DeviceID) (telemetry.Sample, bool) {
		for _, s := range list {
			if s.Key.Device == dev {
				return s, true
			}
		}
		return telemetry.Sample{}, false
	}

	got, err := store.LatestSamplesSince(bg, jan10)
	if err != nil {
		t.Fatal(err)
	}
	s1, ok1 := find(got, dev1)
	if !ok1 || s1.Key.Boot != 2 || s1.Key.Seq != 1 || s1.Values[telemetry.MetricTemperatureC] != 20 {
		t.Fatalf("device 1 = %+v (found=%v); the higher boot counter must win", s1.Key, ok1)
	}
	if s2, ok := find(got, dev2); !ok || s2.Values[telemetry.MetricTemperatureC] != 30 {
		t.Fatalf("device 2 = %+v (found=%v)", s2.Key, ok)
	}
	if s3, ok := find(got, dev3); !ok || s3.Key.Seq != 10 {
		t.Fatalf("device 3 = %+v (found=%v); its newest record is sequence 10", s3.Key, ok)
	}
	for i := 1; i < len(got); i++ {
		if got[i-1].Key.Device >= got[i].Key.Device {
			t.Fatalf("records must be ordered by device: %s before %s", got[i-1].Key.Device, got[i].Key.Device)
		}
	}

	recent, err := store.LatestSamplesSince(bg, jan10.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := find(recent, dev1); ok {
		t.Error("device 1 stopped reporting long before the cutoff")
	}
	if _, ok := find(recent, dev2); !ok {
		t.Error("device 2 reported after the cutoff")
	}

	backlog, err := store.LatestSamplesSince(bg, jan10.Add(20*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if s3, ok := find(backlog, dev3); ok {
		t.Fatalf("device 3's newest record is old; the recent backlog record %+v must not stand in for it", s3.Key)
	}
}
