package telemetry

import (
	"sync"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const latestDevice devices.DeviceID = "ESP32-S3-202611-15-LATESTLATEST"

const latestOther devices.DeviceID = "ESP32-S3-202611-15-LATESTOTHER1"

func latestSample(dev devices.DeviceID, boot uint32, seq uint64, temp float64) Sample {
	s := mk(dev, seq, aggStart.Add(time.Duration(seq)*time.Second), map[Metric]float64{MetricTemperatureC: temp})
	s.Key.Boot = boot
	return s
}

func apply(t *testing.T, l *LatestStore, s Sample) ApplyResult {
	t.Helper()
	res, err := l.Apply(s)
	if err != nil {
		t.Fatalf("Apply(%v) error = %v", s.Key, err)
	}
	return res
}

func TestLatestFirstSampleIsApplied(t *testing.T) {
	l := NewLatestStore()
	res := apply(t, l, latestSample(latestDevice, 1, 1, 20))
	if res.Outcome != OutcomeApplied || res.MissingKnown {
		t.Fatalf("unexpected result: %+v", res)
	}
	if got, ok := l.Get(latestDevice); !ok || got.Key.Seq != 1 {
		t.Fatalf("Get() = %+v, %v", got, ok)
	}
	if _, ok := l.Get(latestOther); ok {
		t.Fatal("Get() of an unknown device should report false")
	}
}

func TestLatestSequenceAndGaps(t *testing.T) {
	l := NewLatestStore()
	apply(t, l, latestSample(latestDevice, 1, 1, 20))

	res := apply(t, l, latestSample(latestDevice, 1, 2, 21))
	if res.Outcome != OutcomeApplied || res.Missing != 0 || !res.MissingKnown {
		t.Fatalf("consecutive sample: %+v", res)
	}

	res = apply(t, l, latestSample(latestDevice, 1, 6, 22))
	if res.Outcome != OutcomeApplied || res.Missing != 3 || !res.MissingKnown {
		t.Fatalf("gap of three: %+v", res)
	}
	if got, _ := l.Get(latestDevice); got.Key.Seq != 6 {
		t.Fatalf("live sequence = %d, want 6", got.Key.Seq)
	}
}

func TestLatestDuplicateAndStaleDoNotOverwrite(t *testing.T) {
	l := NewLatestStore()
	apply(t, l, latestSample(latestDevice, 1, 10, 30))

	dup := latestSample(latestDevice, 1, 10, 99)
	if res := apply(t, l, dup); res.Outcome != OutcomeDuplicate {
		t.Fatalf("duplicate: %+v", res)
	}
	old := latestSample(latestDevice, 1, 9, 99)
	if res := apply(t, l, old); res.Outcome != OutcomeStale {
		t.Fatalf("out-of-order: %+v", res)
	}

	got, _ := l.Get(latestDevice)
	if got.Key.Seq != 10 || got.Values[MetricTemperatureC] != 30 {
		t.Fatalf("older or duplicate sample overwrote the live state: %+v", got)
	}
}

func TestLatestRebootStartsNewBoot(t *testing.T) {
	l := NewLatestStore()
	apply(t, l, latestSample(latestDevice, 1, 500, 20))

	res := apply(t, l, latestSample(latestDevice, 2, 1, 21))
	if res.Outcome != OutcomeApplied || res.MissingKnown {
		t.Fatalf("after a reboot the gap is unknowable: %+v", res)
	}
	if got, _ := l.Get(latestDevice); got.Key.Boot != 2 {
		t.Fatalf("live boot = %d, want 2", got.Key.Boot)
	}

	late := latestSample(latestDevice, 1, 501, 99)
	if res := apply(t, l, late); res.Outcome != OutcomeStale {
		t.Fatalf("a late record from the previous boot must be stale: %+v", res)
	}
}

func TestLatestIgnoresWallClock(t *testing.T) {
	l := NewLatestStore()
	newer := latestSample(latestDevice, 1, 2, 20)
	apply(t, l, newer)

	olderButLaterClock := latestSample(latestDevice, 1, 1, 99)
	olderButLaterClock.DeviceTime = newer.DeviceTime.Add(time.Hour)
	olderButLaterClock.ReceivedAt = olderButLaterClock.DeviceTime.Add(time.Second)
	if res := apply(t, l, olderButLaterClock); res.Outcome != OutcomeStale {
		t.Fatalf("ordering must follow the sequence, not the clock: %+v", res)
	}
}

func TestLatestDevicesAreIndependent(t *testing.T) {
	l := NewLatestStore()
	apply(t, l, latestSample(latestDevice, 1, 50, 20))
	if res := apply(t, l, latestSample(latestOther, 1, 1, 25)); res.Outcome != OutcomeApplied {
		t.Fatalf("a different device must have its own live state: %+v", res)
	}
}

func TestLatestRejectsInvalidSample(t *testing.T) {
	l := NewLatestStore()
	bad := latestSample(latestDevice, 1, 1, 500)
	if _, err := l.Apply(bad); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("Apply(invalid) error = %v, want invalid", err)
	}
	if _, ok := l.Get(latestDevice); ok {
		t.Fatal("an invalid sample must not create live state")
	}
}

func TestLatestStoresCopies(t *testing.T) {
	l := NewLatestStore()
	s := latestSample(latestDevice, 1, 1, 20)
	apply(t, l, s)

	s.Values[MetricTemperatureC] = 99
	got, _ := l.Get(latestDevice)
	if got.Values[MetricTemperatureC] != 20 {
		t.Fatal("changing the caller's sample changed the stored one")
	}

	got.Values[MetricTemperatureC] = 77
	again, _ := l.Get(latestDevice)
	if again.Values[MetricTemperatureC] != 20 {
		t.Fatal("changing a returned sample changed the stored one")
	}
}

func TestLatestConcurrentApplyKeepsNewest(t *testing.T) {
	l := NewLatestStore()
	const n = 200

	var wg sync.WaitGroup
	for i := n; i >= 1; i-- {
		wg.Add(1)
		go func(seq uint64) {
			defer wg.Done()
			_, _ = l.Apply(latestSample(latestDevice, 1, seq, 20))
		}(uint64(i))
	}
	wg.Wait()

	got, ok := l.Get(latestDevice)
	if !ok || got.Key.Seq != n {
		t.Fatalf("live sequence = %d, want %d", got.Key.Seq, n)
	}
}

func TestOutcomeString(t *testing.T) {
	names := map[Outcome]string{
		OutcomeApplied:   "applied",
		OutcomeDuplicate: "duplicate",
		OutcomeStale:     "stale",
		OutcomeInvalid:   "invalid",
		Outcome(99):      "invalid",
	}
	for o, want := range names {
		if got := o.String(); got != want {
			t.Errorf("Outcome(%d).String() = %q, want %q", o, got, want)
		}
	}
}
