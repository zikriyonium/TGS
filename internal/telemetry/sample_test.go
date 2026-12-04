package telemetry

import (
	"math"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const sampleDevice devices.DeviceID = "ESP32-S3-202611-15-SAMPLESAMPLE"

var sampleTime = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func validSample() Sample {
	return Sample{
		Key:         RecordKey{Device: sampleDevice, Boot: 1, Seq: 1},
		DeviceTime:  sampleTime,
		ReceivedAt:  sampleTime.Add(time.Second),
		ClockSynced: true,
		Values:      map[Metric]float64{MetricTemperatureC: 27.5, MetricHumidityPct: 68},
	}
}

func TestSampleValidateAcceptsValidSamples(t *testing.T) {
	if err := validSample().Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}

	onlyFault := validSample()
	onlyFault.Values = nil
	onlyFault.Faulted = map[Metric]bool{MetricSoilMoisturePct: true}
	if err := onlyFault.Validate(); err != nil {
		t.Errorf("a sample with only a fault should be valid: %v", err)
	}

	unsynced := validSample()
	unsynced.ClockSynced = false
	unsynced.DeviceTime = sampleTime.Add(24 * time.Hour)
	if err := unsynced.Validate(); err != nil {
		t.Errorf("an unsynchronised clock may carry any device time: %v", err)
	}

	withinSkew := validSample()
	withinSkew.DeviceTime = withinSkew.ReceivedAt.Add(4 * time.Minute)
	if err := withinSkew.Validate(); err != nil {
		t.Errorf("a small clock skew should be accepted: %v", err)
	}
}

func TestSampleValidateRejectsInvalidSamples(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(s *Sample)
		code   string
	}{
		{"invalid device", func(s *Sample) { s.Key.Device = "bad" }, "device_id_invalid"},
		{"no device time", func(s *Sample) { s.DeviceTime = time.Time{} }, "sample_time_invalid"},
		{"no receive time", func(s *Sample) { s.ReceivedAt = time.Time{} }, "sample_time_invalid"},
		{"time in the future", func(s *Sample) { s.DeviceTime = s.ReceivedAt.Add(10 * time.Minute) }, "sample_time_in_future"},
		{"no values and no faults", func(s *Sample) { s.Values = nil }, "sample_empty"},
		{"false fault is not a fault", func(s *Sample) {
			s.Values = nil
			s.Faulted = map[Metric]bool{MetricRainMM: false}
		}, "sample_empty"},
		{"unknown metric", func(s *Sample) { s.Values = map[Metric]float64{Metric("wind_kmh"): 5} }, "metric_unknown"},
		{"NaN value", func(s *Sample) { s.Values = map[Metric]float64{MetricTemperatureC: math.NaN()} }, "metric_value_invalid"},
		{"out of range", func(s *Sample) { s.Values = map[Metric]float64{MetricTemperatureC: 500} }, "metric_out_of_range"},
		{"value and fault", func(s *Sample) { s.Faulted = map[Metric]bool{MetricTemperatureC: true} }, "sample_fault_conflict"},
		{"unknown faulted metric", func(s *Sample) { s.Faulted = map[Metric]bool{Metric("wind_kmh"): true} }, "metric_unknown"},
	}
	for _, tt := range tests {
		s := validSample()
		tt.mutate(&s)
		err := s.Validate()
		if apperr.KindOf(err) != apperr.KindInvalid || apperr.CodeOf(err) != tt.code {
			t.Errorf("%s: Validate() = %v, want invalid/%s", tt.name, err, tt.code)
		}
	}
}

func TestSampleCloneSharesNoMaps(t *testing.T) {
	s := validSample()
	s.Faulted = map[Metric]bool{MetricSoilMoisturePct: true}
	c := s.Clone()

	c.Values[MetricTemperatureC] = 99
	c.Faulted[MetricRainMM] = true

	if s.Values[MetricTemperatureC] != 27.5 {
		t.Error("changing the clone changed the original values")
	}
	if s.Faulted[MetricRainMM] {
		t.Error("changing the clone changed the original faults")
	}
}
