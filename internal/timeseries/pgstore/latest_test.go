package pgstore

import (
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

func TestLatestSampleUsesBootAndSequenceNotTheClock(t *testing.T) {
	store, pool := newStore(t)
	dev := newDevice(t, pool)

	if _, err := store.LatestSample(bg, dev); apperr.CodeOf(err) != "reading_not_found" {
		t.Fatalf("a device without samples: %v", err)
	}
	if _, err := store.LatestSample(bg, "bad"); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("an invalid device ID: %v", err)
	}

	newer := mkSample(dev, 2, 1, jan10, 21)
	older := mkSample(dev, 1, 500, jan10.Add(time.Hour), 99-60)
	unsynced := mkSample(dev, 2, 2, jan10.Add(-time.Hour), 22)
	unsynced.ClockSynced = false
	unsynced.Faulted = map[telemetry.Metric]bool{telemetry.MetricSoilMoisturePct: true}
	for _, s := range []telemetry.Sample{newer, older, unsynced} {
		if _, err := store.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}

	got, err := store.LatestSample(bg, dev)
	if err != nil {
		t.Fatal(err)
	}
	if got.Key.Boot != 2 || got.Key.Seq != 2 || got.ClockSynced || !got.Faulted[telemetry.MetricSoilMoisturePct] {
		t.Fatalf("latest = %+v; the record with the highest (boot, seq) wins, even from an unsynchronised clock", got)
	}
}
