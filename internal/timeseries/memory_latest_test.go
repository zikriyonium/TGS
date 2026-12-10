package timeseries

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLatestSamplesSince(t *testing.T) {
	store := NewMemoryStore()
	insert := func(dev string, boot uint32, seq uint64, at time.Time) {
		t.Helper()
		s := makeSample(tsDevice, seq, at, float64(seq))
		s.Key.Device = tsDevice
		if dev == "other" {
			s.Key.Device = tsOther
		}
		s.Key.Boot = boot
		if _, err := store.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}

	insert("main", 1, 1, hourStart)
	insert("main", 1, 3, hourStart.Add(time.Minute))
	insert("main", 2, 1, hourStart.Add(2*time.Minute))
	insert("other", 1, 7, hourStart.Add(3*time.Hour))

	got, err := store.LatestSamplesSince(bg, hourStart)
	if err != nil || len(got) != 2 {
		t.Fatalf("LatestSamplesSince() = %+v, %v; want one record per device", got, err)
	}
	if got[0].Key.Device != tsDevice || got[0].Key.Boot != 2 || got[0].Key.Seq != 1 {
		t.Fatalf("the higher boot counter must win over a higher sequence: %+v", got[0].Key)
	}
	if got[1].Key.Device != tsOther || got[1].Key.Seq != 7 {
		t.Fatalf("second record = %+v", got[1].Key)
	}

	recent, err := store.LatestSamplesSince(bg, hourStart.Add(2*time.Hour))
	if err != nil || len(recent) != 1 || recent[0].Key.Device != tsOther {
		t.Fatalf("a device whose newest record is older than the cutoff must be left out: %+v, %v", recent, err)
	}

	got[0].Values["temperature_c"] = 999
	again, _ := store.LatestSamplesSince(bg, hourStart)
	if again[0].Values["temperature_c"] == 999 {
		t.Fatal("the result must be a copy")
	}
}

func TestLatestSamplesIgnoreALateBacklogRecord(t *testing.T) {
	store := NewMemoryStore()

	newest := makeSample(tsDevice, 10, hourStart, 10)
	if _, err := store.InsertSample(bg, newest); err != nil {
		t.Fatal(err)
	}
	backlog := makeSample(tsDevice, 5, hourStart.Add(30*time.Minute), 5)
	if _, err := store.InsertSample(bg, backlog); err != nil {
		t.Fatal(err)
	}

	got, err := store.LatestSamplesSince(bg, hourStart.Add(20*time.Minute))
	if err != nil || len(got) != 0 {
		t.Fatalf("got %+v, %v; the newest record (sequence 10) is old, and a recent backlog record must not stand in for it", got, err)
	}
}

func TestLatestSamplesHonourCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewMemoryStore().LatestSamplesSince(ctx, hourStart); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context canceled", err)
	}
}
