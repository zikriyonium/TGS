package telemetry

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const aggDevice devices.DeviceID = "ESP32-S3-202611-15-AGGAGGAGGAGG"

const aggOtherDevice devices.DeviceID = "ESP32-S3-202611-15-OTHEROTHEROT"

var aggStart = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

var aggOpts = Options{ExpectedInterval: 15 * time.Minute}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func mk(dev devices.DeviceID, seq uint64, at time.Time, values map[Metric]float64) Sample {
	return Sample{
		Key:         RecordKey{Device: dev, Boot: 1, Seq: seq},
		DeviceTime:  at,
		ReceivedAt:  at.Add(time.Second),
		ClockSynced: true,
		Values:      values,
	}
}

// hourOf builds one sample per 15 minutes starting at start.
func hourOf(dev devices.DeviceID, start time.Time, seq0 uint64, temps, rain []float64) []Sample {
	out := make([]Sample, 0, len(temps))
	for i, temp := range temps {
		at := start.Add(time.Duration(i) * 15 * time.Minute)
		out = append(out, mk(dev, seq0+uint64(i), at, map[Metric]float64{MetricTemperatureC: temp, MetricRainMM: rain[i]}))
	}
	return out
}

func firstHour() []Sample {
	return hourOf(aggDevice, aggStart, 1, []float64{10, 20, 30, 40}, []float64{0.5, 0, 1.5, 0})
}

func secondHour() []Sample {
	return hourOf(aggDevice, aggStart.Add(time.Hour), 5, []float64{50, 60, 70, 80}, []float64{0, 2, 0, 1})
}

func mustAggregate(t *testing.T, samples []Sample) Aggregate {
	t.Helper()
	agg, err := AggregateWindow(aggDevice, aggStart, aggStart.Add(time.Hour), aggOpts, samples)
	if err != nil {
		t.Fatalf("AggregateWindow() error = %v", err)
	}
	return agg
}

func TestAggregateCompleteHour(t *testing.T) {
	agg := mustAggregate(t, firstHour())

	if agg.SampleCount != 4 || agg.ExpectedCount != 4 || !near(agg.Completeness, 1) || agg.Partial {
		t.Fatalf("unexpected counts: %+v", agg)
	}
	temp := agg.Metrics[MetricTemperatureC]
	if temp.Count != 4 || temp.Min != 10 || temp.Max != 40 || !near(temp.Mean, 25) {
		t.Fatalf("unexpected temperature stats: %+v", temp)
	}
	if !near(agg.RainTotalMM, 2) {
		t.Fatalf("RainTotalMM = %v, want 2", agg.RainTotalMM)
	}
	if !slices.Equal(agg.CalibrationVersions, []uint32{0}) {
		t.Fatalf("CalibrationVersions = %v", agg.CalibrationVersions)
	}
	if !agg.Start.Equal(aggStart) || !agg.End.Equal(aggStart.Add(time.Hour)) || agg.Simulated {
		t.Fatalf("unexpected window or flags: %+v", agg)
	}
}

func TestAggregateIncompleteHourIsPartial(t *testing.T) {
	agg := mustAggregate(t, firstHour()[:3])
	if agg.SampleCount != 3 || !near(agg.Completeness, 0.75) || !agg.Partial {
		t.Fatalf("unexpected result: %+v", agg)
	}
}

func TestAggregateOpenWindowIsPartial(t *testing.T) {
	opts := aggOpts
	opts.AsOf = aggStart.Add(30 * time.Minute)
	agg, err := AggregateWindow(aggDevice, aggStart, aggStart.Add(time.Hour), opts, firstHour())
	if err != nil {
		t.Fatal(err)
	}
	if !agg.Partial {
		t.Fatal("a window that has not ended must be labelled partial")
	}

	opts.AsOf = aggStart.Add(2 * time.Hour)
	agg, err = AggregateWindow(aggDevice, aggStart, aggStart.Add(time.Hour), opts, firstHour())
	if err != nil {
		t.Fatal(err)
	}
	if agg.Partial {
		t.Fatal("a complete, closed window must not be partial")
	}
}

func TestAggregateCompleteAtThreshold(t *testing.T) {
	opts := aggOpts
	opts.CompleteAt = 0.7
	agg, err := AggregateWindow(aggDevice, aggStart, aggStart.Add(time.Hour), opts, firstHour()[:3])
	if err != nil {
		t.Fatal(err)
	}
	if agg.Partial {
		t.Fatal("0.75 completeness should not be partial with a 0.7 threshold")
	}
}

func TestAggregateCountsDuplicatesOnce(t *testing.T) {
	samples := firstHour()
	samples = append(samples, samples[0])
	if agg := mustAggregate(t, samples); agg.SampleCount != 4 {
		t.Fatalf("SampleCount = %d, want 4", agg.SampleCount)
	}
}

func TestAggregateRejectsInvalidAndSkipsUnsynced(t *testing.T) {
	samples := firstHour()
	samples = append(samples, mk(aggDevice, 90, aggStart.Add(5*time.Minute), map[Metric]float64{MetricTemperatureC: 500}))

	unsynced := mk(aggDevice, 91, aggStart.Add(6*time.Minute), map[Metric]float64{MetricTemperatureC: 22})
	unsynced.ClockSynced = false
	samples = append(samples, unsynced)

	agg := mustAggregate(t, samples)
	if agg.SampleCount != 4 || agg.RejectedSamples != 1 || agg.UnsyncedSamples != 1 {
		t.Fatalf("unexpected counters: %+v", agg)
	}
}

func TestAggregateWindowBoundaries(t *testing.T) {
	samples := firstHour()
	samples = append(samples,
		mk(aggDevice, 80, aggStart.Add(time.Hour), map[Metric]float64{MetricTemperatureC: 99}),
		mk(aggDevice, 81, aggStart.Add(-time.Second), map[Metric]float64{MetricTemperatureC: 99}),
	)
	agg := mustAggregate(t, samples)
	if agg.SampleCount != 4 || agg.Metrics[MetricTemperatureC].Max != 40 {
		t.Fatalf("samples outside [start, end) must be ignored: %+v", agg)
	}
}

func TestAggregateSkipsFaultedMetrics(t *testing.T) {
	samples := firstHour()
	samples[0].Values[MetricHumidityPct] = 60
	samples[1].Values[MetricHumidityPct] = 80
	samples[2].Faulted = map[Metric]bool{MetricHumidityPct: true}

	agg := mustAggregate(t, samples)
	h := agg.Metrics[MetricHumidityPct]
	if h.Count != 2 || !near(h.Mean, 70) {
		t.Fatalf("humidity stats should only cover working readings: %+v", h)
	}
	if agg.Metrics[MetricTemperatureC].Count != 4 {
		t.Fatalf("other metrics must be unaffected: %+v", agg.Metrics[MetricTemperatureC])
	}
}

func TestAggregateErrors(t *testing.T) {
	end := aggStart.Add(time.Hour)

	if _, err := AggregateWindow(aggDevice, aggStart, end, aggOpts, append(firstHour(), mk(aggOtherDevice, 1, aggStart, map[Metric]float64{MetricTemperatureC: 1}))); apperr.CodeOf(err) != "aggregate_device_mismatch" {
		t.Errorf("foreign sample error = %v", err)
	}

	mixed := firstHour()
	mixed[1].Simulated = true
	if _, err := AggregateWindow(aggDevice, aggStart, end, aggOpts, mixed); apperr.CodeOf(err) != "aggregate_mixed_simulated" {
		t.Errorf("mixed simulated error = %v", err)
	}

	invalid := []struct {
		name  string
		dev   devices.DeviceID
		start time.Time
		end   time.Time
		opts  Options
	}{
		{"no interval", aggDevice, aggStart, end, Options{}},
		{"threshold above one", aggDevice, aggStart, end, Options{ExpectedInterval: time.Minute, CompleteAt: 1.5}},
		{"negative threshold", aggDevice, aggStart, end, Options{ExpectedInterval: time.Minute, CompleteAt: -0.1}},
		{"end before start", aggDevice, end, aggStart, aggOpts},
		{"empty window", aggDevice, aggStart, aggStart, aggOpts},
		{"window shorter than interval", aggDevice, aggStart, aggStart.Add(time.Minute), aggOpts},
		{"invalid device", "bad", aggStart, end, aggOpts},
	}
	for _, tt := range invalid {
		if _, err := AggregateWindow(tt.dev, tt.start, tt.end, tt.opts, nil); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid", tt.name, err)
		}
	}
}

func TestAggregateSimulatedFlag(t *testing.T) {
	samples := firstHour()
	for i := range samples {
		samples[i].Simulated = true
	}
	if agg := mustAggregate(t, samples); !agg.Simulated {
		t.Fatal("an aggregate of simulated samples must be flagged simulated")
	}
}

func TestAggregateTracksCalibrationVersions(t *testing.T) {
	samples := firstHour()
	samples[2].CalibrationVersion = 2
	samples[3].CalibrationVersion = 2
	agg := mustAggregate(t, samples)
	if !slices.Equal(agg.CalibrationVersions, []uint32{0, 2}) {
		t.Fatalf("CalibrationVersions = %v, want [0 2]", agg.CalibrationVersions)
	}
}

func TestCombineMatchesDirectAggregation(t *testing.T) {
	hour1 := mustAggregate(t, firstHour())
	hour2, err := AggregateWindow(aggDevice, aggStart.Add(time.Hour), aggStart.Add(2*time.Hour), aggOpts, secondHour())
	if err != nil {
		t.Fatal(err)
	}

	end := aggStart.Add(2 * time.Hour)
	combined, err := Combine(aggDevice, aggStart, end, aggOpts, []Aggregate{hour2, hour1})
	if err != nil {
		t.Fatalf("Combine() error = %v", err)
	}
	direct, err := AggregateWindow(aggDevice, aggStart, end, aggOpts, append(firstHour(), secondHour()...))
	if err != nil {
		t.Fatal(err)
	}

	if combined.SampleCount != 8 || combined.ExpectedCount != 8 || !near(combined.Completeness, 1) || combined.Partial {
		t.Fatalf("unexpected combined counts: %+v", combined)
	}
	if combined.SampleCount != direct.SampleCount || !near(combined.RainTotalMM, direct.RainTotalMM) || !near(combined.RainTotalMM, 5) {
		t.Fatalf("rain or counts differ: combined=%+v direct=%+v", combined, direct)
	}
	ct, dt := combined.Metrics[MetricTemperatureC], direct.Metrics[MetricTemperatureC]
	if ct.Count != dt.Count || ct.Min != dt.Min || ct.Max != dt.Max || !near(ct.Mean, dt.Mean) || !near(ct.Mean, 45) {
		t.Fatalf("temperature stats differ: combined=%+v direct=%+v", ct, dt)
	}
}

func TestCombineWeightsMeanByCount(t *testing.T) {
	heavy := mustAggregate(t, firstHour())
	light, err := AggregateWindow(aggDevice, aggStart.Add(time.Hour), aggStart.Add(2*time.Hour), aggOpts, hourOf(aggDevice, aggStart.Add(time.Hour), 5, []float64{75}, []float64{0}))
	if err != nil {
		t.Fatal(err)
	}

	combined, err := Combine(aggDevice, aggStart, aggStart.Add(2*time.Hour), aggOpts, []Aggregate{heavy, light})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := combined.Metrics[MetricTemperatureC].Mean, (10.0+20+30+40+75)/5; !near(got, want) {
		t.Fatalf("weighted mean = %v, want %v", got, want)
	}
}

func TestCombineMissingHoursLowerCompleteness(t *testing.T) {
	hour1 := mustAggregate(t, firstHour())
	combined, err := Combine(aggDevice, aggStart, aggStart.Add(3*time.Hour), aggOpts, []Aggregate{hour1})
	if err != nil {
		t.Fatal(err)
	}
	if combined.ExpectedCount != 12 || combined.SampleCount != 4 || !near(combined.Completeness, 4.0/12.0) || !combined.Partial {
		t.Fatalf("a missing hour must lower completeness: %+v", combined)
	}
}

func TestCombinePropagatesPartialAndOpenWindow(t *testing.T) {
	hour1 := mustAggregate(t, firstHour()[:3])
	if !hour1.Partial {
		t.Fatal("test setup: hour1 should be partial")
	}
	combined, err := Combine(aggDevice, aggStart, aggStart.Add(time.Hour), Options{ExpectedInterval: 15 * time.Minute, CompleteAt: 0.1}, []Aggregate{hour1})
	if err != nil {
		t.Fatal(err)
	}
	if !combined.Partial {
		t.Fatal("a partial part must make the combination partial")
	}

	complete := mustAggregate(t, firstHour())
	opts := aggOpts
	opts.AsOf = aggStart.Add(30 * time.Minute)
	combined, err = Combine(aggDevice, aggStart, aggStart.Add(time.Hour), opts, []Aggregate{complete})
	if err != nil {
		t.Fatal(err)
	}
	if !combined.Partial {
		t.Fatal("an open period must be partial")
	}
}

func TestCombineErrors(t *testing.T) {
	hour1 := mustAggregate(t, firstHour())
	end := aggStart.Add(2 * time.Hour)

	if _, err := Combine(aggDevice, aggStart, end, aggOpts, []Aggregate{hour1, hour1}); apperr.CodeOf(err) != "aggregate_parts_overlap" {
		t.Errorf("overlap error = %v", err)
	}

	outside := hour1
	outside.Start, outside.End = aggStart.Add(3*time.Hour), aggStart.Add(4*time.Hour)
	if _, err := Combine(aggDevice, aggStart, end, aggOpts, []Aggregate{outside}); apperr.CodeOf(err) != "aggregate_part_outside_period" {
		t.Errorf("outside error = %v", err)
	}

	foreign := hour1
	foreign.Device = aggOtherDevice
	if _, err := Combine(aggDevice, aggStart, end, aggOpts, []Aggregate{foreign}); apperr.CodeOf(err) != "aggregate_device_mismatch" {
		t.Errorf("foreign device error = %v", err)
	}

	simulated := mustAggregate(t, firstHour())
	simulated.Simulated = true
	simulated.Start, simulated.End = aggStart.Add(time.Hour), aggStart.Add(2*time.Hour)
	if _, err := Combine(aggDevice, aggStart, end, aggOpts, []Aggregate{hour1, simulated}); apperr.CodeOf(err) != "aggregate_mixed_simulated" {
		t.Errorf("mixed simulated error = %v", err)
	}

	if _, err := Combine(aggDevice, aggStart, end, Options{}, nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("invalid options error = %v", err)
	}
}

func TestCombineOfNothingIsPartialAndEmpty(t *testing.T) {
	combined, err := Combine(aggDevice, aggStart, aggStart.Add(time.Hour), aggOpts, nil)
	if err != nil {
		t.Fatal(err)
	}
	if combined.SampleCount != 0 || combined.Completeness != 0 || !combined.Partial || len(combined.Metrics) != 0 {
		t.Fatalf("unexpected empty combination: %+v", combined)
	}
}
