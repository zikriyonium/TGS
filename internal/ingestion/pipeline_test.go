package ingestion_test

import (
	"context"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/ingestion"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/simulation"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

var simStart = time.Date(2026, 12, 3, 0, 30, 0, 0, time.UTC)

// newestKeys returns the newest record each device produced.
func newestKeys(res simulation.Result) map[string]telemetry.RecordKey {
	newest := make(map[string]telemetry.RecordKey)
	for _, d := range res.Deliveries {
		key := d.Sample.Key
		prev, ok := newest[string(key.Device)]
		if !ok {
			newest[string(key.Device)] = key
			continue
		}
		if c, _ := key.Compare(prev); c > 0 {
			newest[string(key.Device)] = key
		}
	}
	return newest
}

func TestProcessorHandlesAChaoticSimulatedFleet(t *testing.T) {
	sc := simulation.Chaos(simStart, 8, 30*time.Minute, time.Minute, 21)
	res, err := simulation.Run(sc)
	if err != nil {
		t.Fatal(err)
	}
	sum := simulation.Summarize(res)
	if sum.Duplicates == 0 || sum.Buffered == 0 {
		t.Fatalf("the scenario should contain duplicates and backlog: %+v", sum)
	}

	dir := ingestion.NewMemoryDirectory()
	for _, st := range sc.Stations {
		dir.Register(st.Device, true)
	}
	store := timeseries.NewMemoryStore()
	latest := telemetry.NewLatestStore()
	dead := ingestion.NewMemoryDeadLetter(100)
	proc, err := ingestion.NewProcessor(ingestion.ProcessorConfig{
		Directory: dir, Store: store, Latest: latest, DeadLetter: dead,
		Clock: clock.NewFake(simStart.Add(2 * time.Hour)),
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for _, d := range res.Deliveries {
		payload, err := ingestion.EncodeTelemetry(d.Sample)
		if err != nil {
			t.Fatal(err)
		}
		if err := proc.Handle(ctx, simulation.TopicFor(d), payload); err != nil {
			t.Fatalf("Handle(%v) error = %v", d.Sample.Key, err)
		}
	}

	stats := proc.Stats()
	if stats.Received != int64(sum.Deliveries) || stats.Stored != int64(sum.Unique) ||
		stats.Duplicates != int64(sum.Duplicates) || stats.Rejected != 0 {
		t.Fatalf("stats = %+v, simulation summary = %+v", stats, sum)
	}
	if len(dead.Entries()) != 0 {
		t.Fatalf("nothing should be dead-lettered, got %d entries", len(dead.Entries()))
	}

	for _, st := range sc.Stations {
		stored, truncated, err := store.SyncedSamples(ctx, st.Device, simStart, simStart.Add(time.Hour), 1000)
		if err != nil || truncated {
			t.Fatalf("SyncedSamples(%s) error = %v, truncated = %v", st.Device, err, truncated)
		}
		if len(stored) != res.Generated[st.Device] {
			t.Errorf("%s: stored %d samples, the station generated %d", st.Device, len(stored), res.Generated[st.Device])
		}
	}

	for device, want := range newestKeys(res) {
		got, ok := latest.Get(want.Device)
		if !ok || got.Key != want {
			t.Errorf("%s: live state = %v (found=%v), want %v whatever the arrival order", device, got.Key, ok, want)
		}
	}
}

func TestProcessorRejectsSimulatedDataFromARealDevice(t *testing.T) {
	sc := simulation.Baseline(simStart, 2, 10*time.Minute, time.Minute, 4)
	res, err := simulation.Run(sc)
	if err != nil {
		t.Fatal(err)
	}

	dir := ingestion.NewMemoryDirectory()
	dir.Register(sc.Stations[0].Device, true)
	dir.Register(sc.Stations[1].Device, false)
	dead := ingestion.NewMemoryDeadLetter(1000)
	proc, err := ingestion.NewProcessor(ingestion.ProcessorConfig{
		Directory: dir, Store: timeseries.NewMemoryStore(), DeadLetter: dead,
		Clock: clock.NewFake(simStart.Add(time.Hour)),
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, d := range res.Deliveries {
		payload, err := ingestion.EncodeTelemetry(d.Sample)
		if err != nil {
			t.Fatal(err)
		}
		if err := proc.Handle(context.Background(), simulation.TopicFor(d), payload); err != nil {
			t.Fatal(err)
		}
	}

	stats := proc.Stats()
	if stats.Stored != 10 || stats.Rejected != 10 {
		t.Fatalf("only the simulated device may store data: %+v", stats)
	}
	for _, e := range dead.Entries() {
		if e.Code != "simulated_flag_mismatch" {
			t.Fatalf("unexpected rejection code %q", e.Code)
		}
	}
}
