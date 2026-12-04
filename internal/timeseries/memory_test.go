package timeseries

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

var bg = context.Background()

func TestInsertSampleDeduplicates(t *testing.T) {
	store := NewMemoryStore()
	s := makeSample(tsDevice, 1, hourStart, 20)

	if inserted, err := store.InsertSample(bg, s); err != nil || !inserted {
		t.Fatalf("first insert = %v, %v; want true, nil", inserted, err)
	}
	again := makeSample(tsDevice, 1, hourStart, 99)
	if inserted, err := store.InsertSample(bg, again); err != nil || inserted {
		t.Fatalf("redelivery = %v, %v; want false, nil", inserted, err)
	}

	got, _, err := store.SyncedSamples(bg, tsDevice, hourStart, hourStart.Add(time.Hour), 10)
	if err != nil || len(got) != 1 || got[0].Values[telemetry.MetricTemperatureC] != 20 {
		t.Fatalf("redelivery must not overwrite the stored sample: %v, %v", got, err)
	}
}

func TestInsertSampleStoresCopies(t *testing.T) {
	store := NewMemoryStore()
	s := makeSample(tsDevice, 1, hourStart, 20)
	if _, err := store.InsertSample(bg, s); err != nil {
		t.Fatal(err)
	}

	s.Values[telemetry.MetricTemperatureC] = 99
	got, _, _ := store.SyncedSamples(bg, tsDevice, hourStart, hourStart.Add(time.Hour), 10)
	if got[0].Values[telemetry.MetricTemperatureC] != 20 {
		t.Fatal("changing the caller's sample changed the stored one")
	}

	got[0].Values[telemetry.MetricTemperatureC] = 77
	again, _, _ := store.SyncedSamples(bg, tsDevice, hourStart, hourStart.Add(time.Hour), 10)
	if again[0].Values[telemetry.MetricTemperatureC] != 20 {
		t.Fatal("changing a returned sample changed the stored one")
	}
}

func TestInsertSampleRejectsInvalid(t *testing.T) {
	store := NewMemoryStore()
	bad := makeSample(tsDevice, 1, hourStart, 500)
	if _, err := store.InsertSample(bg, bad); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("invalid sample error = %v, want invalid", err)
	}
}

func TestSyncedSamplesFiltersAndOrders(t *testing.T) {
	store := NewMemoryStore()
	end := hourStart.Add(time.Hour)

	insert := func(s telemetry.Sample) {
		t.Helper()
		if _, err := store.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}
	insert(makeSample(tsDevice, 3, hourStart.Add(30*time.Minute), 30))
	insert(makeSample(tsDevice, 1, hourStart, 10))
	insert(makeSample(tsDevice, 2, hourStart.Add(15*time.Minute), 20))
	insert(makeSample(tsDevice, 4, end, 99))
	insert(makeSample(tsDevice, 5, hourStart.Add(-time.Second), 99))
	insert(makeSample(tsOther, 1, hourStart.Add(time.Minute), 99))

	unsynced := makeSample(tsDevice, 6, hourStart.Add(time.Minute), 99)
	unsynced.ClockSynced = false
	insert(unsynced)

	got, truncated, err := store.SyncedSamples(bg, tsDevice, hourStart, end, 10)
	if err != nil || truncated {
		t.Fatalf("SyncedSamples() error = %v, truncated = %v", err, truncated)
	}
	if len(got) != 3 {
		t.Fatalf("got %d samples, want 3 (end is exclusive; other devices and unsynchronised clocks are left out)", len(got))
	}
	for i, wantSeq := range []uint64{1, 2, 3} {
		if got[i].Key.Seq != wantSeq {
			t.Errorf("sample %d has sequence %d, want %d (oldest first)", i, got[i].Key.Seq, wantSeq)
		}
	}
}

func TestSyncedSamplesTruncation(t *testing.T) {
	store := NewMemoryStore()
	for _, s := range hourSamples(tsDevice, 1, hourStart) {
		if _, err := store.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}
	end := hourStart.Add(time.Hour)

	got, truncated, err := store.SyncedSamples(bg, tsDevice, hourStart, end, 3)
	if err != nil || !truncated || len(got) != 3 {
		t.Fatalf("limit 3: len=%d truncated=%v err=%v", len(got), truncated, err)
	}
	got, truncated, err = store.SyncedSamples(bg, tsDevice, hourStart, end, 4)
	if err != nil || truncated || len(got) != 4 {
		t.Fatalf("limit 4: len=%d truncated=%v err=%v", len(got), truncated, err)
	}
}

func TestSyncedSamplesValidation(t *testing.T) {
	store := NewMemoryStore()
	end := hourStart.Add(time.Hour)

	if _, _, err := store.SyncedSamples(bg, tsDevice, hourStart, end, 0); apperr.CodeOf(err) != "limit_invalid" {
		t.Errorf("zero limit error = %v", err)
	}
	if _, _, err := store.SyncedSamples(bg, "bad", hourStart, end, 10); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("invalid device error = %v", err)
	}
	if _, _, err := store.SyncedSamples(bg, tsDevice, hourStart, hourStart, 10); apperr.CodeOf(err) != "time_range_invalid" {
		t.Errorf("empty range error = %v", err)
	}
}

func TestAggregatesPutGetOverwrite(t *testing.T) {
	store := NewMemoryStore()
	agg := validHourAggregate(t)

	if err := store.PutAggregate(bg, GranularityHour, agg); err != nil {
		t.Fatal(err)
	}
	other := agg
	other.Device = tsOther
	if err := store.PutAggregate(bg, GranularityHour, other); err != nil {
		t.Fatal(err)
	}

	end := hourStart.Add(time.Hour)
	got, err := store.Aggregates(bg, tsDevice, GranularityHour, hourStart, end)
	if err != nil || len(got) != 1 || got[0].SampleCount != 4 {
		t.Fatalf("Aggregates() = %v, %v", got, err)
	}

	updated := agg
	updated.SampleCount = 3
	if err := store.PutAggregate(bg, GranularityHour, updated); err != nil {
		t.Fatal(err)
	}
	got, _ = store.Aggregates(bg, tsDevice, GranularityHour, hourStart, end)
	if len(got) != 1 || got[0].SampleCount != 3 {
		t.Fatalf("a recomputed aggregate must replace the old one: %v", got)
	}

	if got, _ := store.Aggregates(bg, tsDevice, GranularityHour, end, end.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("an aggregate that starts before the range must not be returned: %v", got)
	}
	if got, _ := store.Aggregates(bg, tsDevice, GranularityDay, hourStart, end); len(got) != 0 {
		t.Fatalf("aggregates of another granularity must not be returned: %v", got)
	}
}

func TestAggregatesRangeIsHalfOpen(t *testing.T) {
	store := NewMemoryStore()
	agg := validHourAggregate(t)
	if err := store.PutAggregate(bg, GranularityHour, agg); err != nil {
		t.Fatal(err)
	}

	if got, _ := store.Aggregates(bg, tsDevice, GranularityHour, hourStart, hourStart.Add(time.Nanosecond)); len(got) != 1 {
		t.Fatal("an aggregate starting exactly at from must be included")
	}
	if got, _ := store.Aggregates(bg, tsDevice, GranularityHour, hourStart.Add(-time.Hour), hourStart); len(got) != 0 {
		t.Fatal("an aggregate starting exactly at to must be excluded")
	}
}

func TestPutAggregateValidatesAndCopies(t *testing.T) {
	store := NewMemoryStore()
	agg := validHourAggregate(t)

	misaligned := agg
	misaligned.Start = misaligned.Start.Add(30 * time.Minute)
	if err := store.PutAggregate(bg, GranularityHour, misaligned); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("misaligned aggregate error = %v", err)
	}
	if _, err := store.Aggregates(bg, tsDevice, Granularity("week"), hourStart, hourStart.Add(time.Hour)); apperr.CodeOf(err) != "granularity_invalid" {
		t.Errorf("unknown granularity error = %v", err)
	}

	if err := store.PutAggregate(bg, GranularityHour, agg); err != nil {
		t.Fatal(err)
	}
	agg.Metrics[telemetry.MetricTemperatureC] = telemetry.MetricStats{Count: 1, Min: 0, Max: 0, Mean: 0}
	got, _ := store.Aggregates(bg, tsDevice, GranularityHour, hourStart, hourStart.Add(time.Hour))
	if got[0].Metrics[telemetry.MetricTemperatureC].Count != 4 {
		t.Fatal("changing the caller's aggregate changed the stored one")
	}
}

func TestPurgeSamplesBefore(t *testing.T) {
	store := NewMemoryStore()
	old := makeSample(tsDevice, 1, hourStart, 10)
	old.ReceivedAt = hourStart.Add(time.Second)
	recent := makeSample(tsDevice, 2, hourStart.Add(48*time.Hour), 20)
	for _, s := range []telemetry.Sample{old, recent} {
		if _, err := store.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PutAggregate(bg, GranularityHour, validHourAggregate(t)); err != nil {
		t.Fatal(err)
	}

	deleted, err := store.PurgeSamplesBefore(bg, hourStart.Add(24*time.Hour))
	if err != nil || deleted != 1 {
		t.Fatalf("PurgeSamplesBefore() = %d, %v; want 1, nil", deleted, err)
	}

	left, _, _ := store.SyncedSamples(bg, tsDevice, hourStart, hourStart.Add(72*time.Hour), 10)
	if len(left) != 1 || left[0].Key.Seq != 2 {
		t.Fatalf("wrong samples left after the purge: %v", left)
	}
	aggs, _ := store.Aggregates(bg, tsDevice, GranularityHour, hourStart, hourStart.Add(time.Hour))
	if len(aggs) != 1 {
		t.Fatal("a raw purge must not delete aggregates")
	}

	if again, _ := store.PurgeSamplesBefore(bg, hourStart.Add(24*time.Hour)); again != 0 {
		t.Fatalf("purging twice deleted %d samples the second time", again)
	}
}

func TestMemoryStoreHonoursCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	store := NewMemoryStore()
	if _, err := store.InsertSample(ctx, makeSample(tsDevice, 1, hourStart, 20)); !errors.Is(err, context.Canceled) {
		t.Errorf("InsertSample() error = %v", err)
	}
	if _, _, err := store.SyncedSamples(ctx, tsDevice, hourStart, hourStart.Add(time.Hour), 10); !errors.Is(err, context.Canceled) {
		t.Errorf("SyncedSamples() error = %v", err)
	}
	if err := store.PutAggregate(ctx, GranularityHour, validHourAggregate(t)); !errors.Is(err, context.Canceled) {
		t.Errorf("PutAggregate() error = %v", err)
	}
	if _, err := store.PurgeSamplesBefore(ctx, hourStart); !errors.Is(err, context.Canceled) {
		t.Errorf("PurgeSamplesBefore() error = %v", err)
	}
}

func TestConcurrentInsertOfTheSameKeyStoresOnce(t *testing.T) {
	store := NewMemoryStore()

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		inserted int
	)
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := store.InsertSample(bg, makeSample(tsDevice, 1, hourStart, 20))
			if err != nil {
				t.Error(err)
				return
			}
			if ok {
				mu.Lock()
				inserted++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if inserted != 1 {
		t.Fatalf("the same key was stored %d times, want exactly once", inserted)
	}
}
