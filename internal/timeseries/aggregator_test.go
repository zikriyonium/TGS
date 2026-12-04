package timeseries

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

func newTestAggregator(t *testing.T, store Store, clk clock.Clock) *Aggregator {
	t.Helper()
	a, err := NewAggregator(store, clk, 15*time.Minute, 0)
	if err != nil {
		t.Fatalf("NewAggregator() error = %v", err)
	}
	return a
}

func insertAll(t *testing.T, store Store, samples []telemetry.Sample) {
	t.Helper()
	for _, s := range samples {
		if _, err := store.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAggregateHour(t *testing.T) {
	store := NewMemoryStore()
	insertAll(t, store, hourSamples(tsDevice, 1, hourStart))
	clk := clock.NewFake(hourStart.Add(2 * time.Hour))
	agg := newTestAggregator(t, store, clk)

	got, err := agg.AggregateHour(bg, tsDevice, hourStart.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("AggregateHour() error = %v", err)
	}
	if !got.Start.Equal(hourStart) || !got.End.Equal(hourStart.Add(time.Hour)) {
		t.Fatalf("wrong window: %v to %v", got.Start, got.End)
	}
	if got.SampleCount != 4 || got.ExpectedCount != 4 || got.Partial {
		t.Fatalf("unexpected aggregate: %+v", got)
	}
	if mean := got.Metrics[telemetry.MetricTemperatureC].Mean; math.Abs(mean-25) > 1e-9 {
		t.Fatalf("mean temperature = %v, want 25", mean)
	}

	stored, err := store.Aggregates(bg, tsDevice, GranularityHour, hourStart, hourStart.Add(time.Hour))
	if err != nil || len(stored) != 1 || stored[0].SampleCount != 4 {
		t.Fatalf("the aggregate must be stored: %v, %v", stored, err)
	}
}

func TestAggregateHourIsPartialWhileOpenThenRecomputed(t *testing.T) {
	store := NewMemoryStore()
	insertAll(t, store, hourSamples(tsDevice, 1, hourStart))
	clk := clock.NewFake(hourStart.Add(30 * time.Minute))
	agg := newTestAggregator(t, store, clk)

	open, err := agg.AggregateHour(bg, tsDevice, hourStart)
	if err != nil || !open.Partial {
		t.Fatalf("an hour that has not ended must be partial: %+v, %v", open, err)
	}

	clk.Set(hourStart.Add(2 * time.Hour))
	closed, err := agg.AggregateHour(bg, tsDevice, hourStart)
	if err != nil || closed.Partial {
		t.Fatalf("a complete, closed hour must not be partial: %+v, %v", closed, err)
	}

	stored, _ := store.Aggregates(bg, tsDevice, GranularityHour, hourStart, hourStart.Add(time.Hour))
	if len(stored) != 1 || stored[0].Partial {
		t.Fatalf("recomputing must replace the stored aggregate: %v", stored)
	}
}

func TestAggregateHourWithMissingSamplesIsPartial(t *testing.T) {
	store := NewMemoryStore()
	insertAll(t, store, hourSamples(tsDevice, 1, hourStart)[:2])
	agg := newTestAggregator(t, store, clock.NewFake(hourStart.Add(2*time.Hour)))

	got, err := agg.AggregateHour(bg, tsDevice, hourStart)
	if err != nil {
		t.Fatal(err)
	}
	if got.SampleCount != 2 || got.Completeness != 0.5 || !got.Partial {
		t.Fatalf("unexpected aggregate: %+v", got)
	}
}

func TestAggregateHourIgnoresRedeliveredSamples(t *testing.T) {
	store := NewMemoryStore()
	samples := hourSamples(tsDevice, 1, hourStart)
	insertAll(t, store, samples)
	insertAll(t, store, samples)
	agg := newTestAggregator(t, store, clock.NewFake(hourStart.Add(2*time.Hour)))

	got, err := agg.AggregateHour(bg, tsDevice, hourStart)
	if err != nil || got.SampleCount != 4 {
		t.Fatalf("redelivery must not inflate the count: %+v, %v", got, err)
	}
}

func TestAggregateHourRejectsMixedSimulatedAndReal(t *testing.T) {
	store := NewMemoryStore()
	samples := hourSamples(tsDevice, 1, hourStart)
	samples[1].Simulated = true
	insertAll(t, store, samples)
	agg := newTestAggregator(t, store, clock.NewFake(hourStart.Add(2*time.Hour)))

	if _, err := agg.AggregateHour(bg, tsDevice, hourStart); apperr.CodeOf(err) != "aggregate_mixed_simulated" {
		t.Fatalf("error = %v, want aggregate_mixed_simulated", err)
	}
}

type truncatingStore struct {
	*MemoryStore
}

func (truncatingStore) SyncedSamples(context.Context, devices.DeviceID, time.Time, time.Time, int) ([]telemetry.Sample, bool, error) {
	return nil, true, nil
}

func TestAggregateHourRefusesTruncatedReads(t *testing.T) {
	agg := newTestAggregator(t, truncatingStore{NewMemoryStore()}, clock.NewFake(hourStart.Add(2*time.Hour)))
	if _, err := agg.AggregateHour(bg, tsDevice, hourStart); apperr.CodeOf(err) != "aggregate_window_too_large" {
		t.Fatalf("error = %v, want aggregate_window_too_large", err)
	}
}

func TestAggregateDayCombinesStoredHours(t *testing.T) {
	store := NewMemoryStore()
	second := hourStart.Add(time.Hour)
	insertAll(t, store, hourSamples(tsDevice, 1, hourStart))
	insertAll(t, store, hourSamples(tsDevice, 5, second))
	agg := newTestAggregator(t, store, clock.NewFake(hourStart.Add(24*time.Hour)))

	for _, h := range []time.Time{hourStart, second} {
		if _, err := agg.AggregateHour(bg, tsDevice, h); err != nil {
			t.Fatal(err)
		}
	}

	day, err := agg.AggregateDay(bg, tsDevice, hourStart)
	if err != nil {
		t.Fatalf("AggregateDay() error = %v", err)
	}
	dayStart, dayEnd := DayWindow(hourStart)
	if !day.Start.Equal(dayStart) || !day.End.Equal(dayEnd) {
		t.Fatalf("wrong day window: %v to %v", day.Start, day.End)
	}
	if day.SampleCount != 8 || day.ExpectedCount != 96 {
		t.Fatalf("unexpected counts: %+v", day)
	}
	if math.Abs(day.Completeness-8.0/96.0) > 1e-9 || !day.Partial {
		t.Fatalf("a day with only 2 hours of data must be partial: %+v", day)
	}

	stored, err := store.Aggregates(bg, tsDevice, GranularityDay, dayStart, dayEnd)
	if err != nil || len(stored) != 1 || stored[0].SampleCount != 8 {
		t.Fatalf("the daily aggregate must be stored: %v, %v", stored, err)
	}
}

func TestAggregateDayWithoutHoursIsEmptyAndPartial(t *testing.T) {
	agg := newTestAggregator(t, NewMemoryStore(), clock.NewFake(hourStart.Add(24*time.Hour)))
	day, err := agg.AggregateDay(bg, tsDevice, hourStart)
	if err != nil {
		t.Fatal(err)
	}
	if day.SampleCount != 0 || day.Completeness != 0 || !day.Partial {
		t.Fatalf("unexpected empty day: %+v", day)
	}
}

func TestNewAggregatorValidation(t *testing.T) {
	store := NewMemoryStore()
	tests := []struct {
		name       string
		store      Store
		interval   time.Duration
		completeAt float64
	}{
		{"nil store", nil, time.Minute, 0},
		{"zero interval", store, 0, 0},
		{"negative threshold", store, time.Minute, -0.1},
		{"threshold above one", store, time.Minute, 1.1},
		{"NaN threshold", store, time.Minute, math.NaN()},
	}
	for _, tt := range tests {
		if _, err := NewAggregator(tt.store, nil, tt.interval, tt.completeAt); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid", tt.name, err)
		}
	}
	if _, err := NewAggregator(store, nil, time.Minute, 0.9); err != nil {
		t.Errorf("valid configuration rejected: %v", err)
	}
}
