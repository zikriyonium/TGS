package timeseries

import (
	"math"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

const tsDevice devices.DeviceID = "ESP32-S3-202611-15-TIMESERIES01"

const tsOther devices.DeviceID = "ESP32-S3-202611-15-TIMESERIES02"

// hourStart is 15:00 IST on 2026-12-03.
var hourStart = time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)

var tsOptions = telemetry.Options{ExpectedInterval: 15 * time.Minute}

func makeSample(dev devices.DeviceID, seq uint64, at time.Time, temp float64) telemetry.Sample {
	return telemetry.Sample{
		Key:         telemetry.RecordKey{Device: dev, Boot: 1, Seq: seq},
		DeviceTime:  at,
		ReceivedAt:  at.Add(time.Second),
		ClockSynced: true,
		Values:      map[telemetry.Metric]float64{telemetry.MetricTemperatureC: temp},
	}
}

// hourSamples returns four samples, 15 minutes apart, starting at start.
func hourSamples(dev devices.DeviceID, firstSeq uint64, start time.Time) []telemetry.Sample {
	temps := []float64{10, 20, 30, 40}
	out := make([]telemetry.Sample, 0, len(temps))
	for i, temp := range temps {
		at := start.Add(time.Duration(i) * 15 * time.Minute)
		out = append(out, makeSample(dev, firstSeq+uint64(i), at, temp))
	}
	return out
}

func validHourAggregate(t *testing.T) telemetry.Aggregate {
	t.Helper()
	agg, err := telemetry.AggregateWindow(tsDevice, hourStart, hourStart.Add(time.Hour), tsOptions, hourSamples(tsDevice, 1, hourStart))
	if err != nil {
		t.Fatalf("AggregateWindow() error = %v", err)
	}
	return agg
}

func TestGranularityValid(t *testing.T) {
	if !GranularityHour.Valid() || !GranularityDay.Valid() {
		t.Error("hour and day must be valid")
	}
	if Granularity("week").Valid() || Granularity("").Valid() {
		t.Error("unknown granularities must be invalid")
	}
}

func TestValidateRawWindowDays(t *testing.T) {
	for _, n := range []int{1, DefaultRawWindowDays, MaxRawWindowDays} {
		if err := ValidateRawWindowDays(n); err != nil {
			t.Errorf("ValidateRawWindowDays(%d) = %v, want nil", n, err)
		}
	}
	for _, n := range []int{-1, 0, MaxRawWindowDays + 1} {
		if err := ValidateRawWindowDays(n); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("ValidateRawWindowDays(%d) = %v, want invalid", n, err)
		}
	}
	if DefaultRawWindowDays != 14 {
		t.Errorf("the approved default raw window is 14 days, got %d", DefaultRawWindowDays)
	}
}

func TestRawCutoff(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 15, 30, 0, time.UTC)
	got := RawCutoff(now, 14)
	want := time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("RawCutoff() = %v, want %v", got, want)
	}

	other := now.In(time.FixedZone("X", 12*3600))
	if !RawCutoff(other, 14).Equal(want) {
		t.Fatal("RawCutoff() must not depend on the zone of now")
	}
}

func TestValidateSampleForStorage(t *testing.T) {
	good := makeSample(tsDevice, 1, hourStart, 20)
	if err := ValidateSampleForStorage(good); err != nil {
		t.Fatalf("valid sample rejected: %v", err)
	}

	bad := makeSample(tsDevice, 1, hourStart, 500)
	if err := ValidateSampleForStorage(bad); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("out-of-range sample error = %v, want invalid", err)
	}

	huge := makeSample(tsDevice, math.MaxInt64, hourStart, 20)
	if err := ValidateSampleForStorage(huge); err != nil {
		t.Errorf("the largest storable sequence must be accepted: %v", err)
	}
	huge.Key.Seq = math.MaxInt64 + 1
	if err := ValidateSampleForStorage(huge); apperr.CodeOf(err) != "sample_seq_out_of_range" {
		t.Errorf("oversized sequence error = %v", err)
	}
}

func TestValidateAggregate(t *testing.T) {
	if err := ValidateAggregate(GranularityHour, validHourAggregate(t)); err != nil {
		t.Fatalf("valid hour aggregate rejected: %v", err)
	}

	dayStart, dayEnd := DayWindow(hourStart)
	day := telemetry.Aggregate{
		Device:        tsDevice,
		Start:         dayStart,
		End:           dayEnd,
		SampleCount:   4,
		ExpectedCount: 96,
		Completeness:  4.0 / 96.0,
		Partial:       true,
	}
	if err := ValidateAggregate(GranularityDay, day); err != nil {
		t.Fatalf("valid day aggregate rejected: %v", err)
	}
	if err := ValidateAggregate(GranularityHour, day); apperr.CodeOf(err) != "aggregate_window_misaligned" {
		t.Errorf("a day window is not an hour window: %v", err)
	}
	if err := ValidateAggregate(Granularity("week"), day); apperr.CodeOf(err) != "granularity_invalid" {
		t.Errorf("unknown granularity error = %v", err)
	}

	tests := []struct {
		name   string
		mutate func(a *telemetry.Aggregate)
		code   string
	}{
		{"invalid device", func(a *telemetry.Aggregate) { a.Device = "bad" }, "device_id_invalid"},
		{"start shifted by 30 minutes", func(a *telemetry.Aggregate) { a.Start = a.Start.Add(30 * time.Minute) }, "aggregate_window_misaligned"},
		{"end shifted", func(a *telemetry.Aggregate) { a.End = a.End.Add(time.Minute) }, "aggregate_window_misaligned"},
		{"negative sample count", func(a *telemetry.Aggregate) { a.SampleCount = -1 }, "aggregate_counts_invalid"},
		{"zero expected count", func(a *telemetry.Aggregate) { a.ExpectedCount = 0 }, "aggregate_counts_invalid"},
		{"negative rejected count", func(a *telemetry.Aggregate) { a.RejectedSamples = -1 }, "aggregate_counts_invalid"},
		{"completeness above one", func(a *telemetry.Aggregate) { a.Completeness = 1.5 }, "aggregate_completeness_invalid"},
		{"completeness NaN", func(a *telemetry.Aggregate) { a.Completeness = math.NaN() }, "aggregate_completeness_invalid"},
		{"negative rain", func(a *telemetry.Aggregate) { a.RainTotalMM = -1 }, "aggregate_rain_invalid"},
		{"unknown metric", func(a *telemetry.Aggregate) {
			a.Metrics = map[telemetry.Metric]telemetry.MetricStats{telemetry.Metric("wind_kmh"): {Count: 1}}
		}, "aggregate_metrics_invalid"},
		{"metric without samples", func(a *telemetry.Aggregate) {
			a.Metrics = map[telemetry.Metric]telemetry.MetricStats{telemetry.MetricTemperatureC: {}}
		}, "aggregate_metrics_invalid"},
		{"minimum above maximum", func(a *telemetry.Aggregate) {
			a.Metrics = map[telemetry.Metric]telemetry.MetricStats{
				telemetry.MetricTemperatureC: {Count: 1, Min: 5, Max: 1, Mean: 3},
			}
		}, "aggregate_metrics_invalid"},
	}
	for _, tt := range tests {
		a := validHourAggregate(t)
		tt.mutate(&a)
		err := ValidateAggregate(GranularityHour, a)
		if apperr.KindOf(err) != apperr.KindInvalid || apperr.CodeOf(err) != tt.code {
			t.Errorf("%s: ValidateAggregate() = %v, want invalid/%s", tt.name, err, tt.code)
		}
	}
}
