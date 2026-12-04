package telemetry

import (
	"math"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestValidateValue(t *testing.T) {
	tests := []struct {
		metric Metric
		value  float64
		ok     bool
	}{
		{MetricTemperatureC, 27, true},
		{MetricTemperatureC, -40, true},
		{MetricTemperatureC, 85, true},
		{MetricTemperatureC, -40.1, false},
		{MetricTemperatureC, 85.1, false},
		{MetricHumidityPct, 0, true},
		{MetricHumidityPct, 100, true},
		{MetricHumidityPct, 100.1, false},
		{MetricHumidityPct, -0.1, false},
		{MetricPressureHPa, 1013, true},
		{MetricPressureHPa, 299, false},
		{MetricPressureHPa, 1101, false},
		{MetricDewPointC, 20, true},
		{MetricDewPointC, -81, false},
		{MetricSoilMoisturePct, 42, true},
		{MetricSoilMoisturePct, 101, false},
		{MetricRainMM, 0, true},
		{MetricRainMM, 500, true},
		{MetricRainMM, 501, false},
		{MetricRainMM, -1, false},
		{MetricBatteryV, 3.7, true},
		{MetricBatteryV, 31, false},
		{MetricTemperatureC, math.NaN(), false},
		{MetricTemperatureC, math.Inf(1), false},
		{MetricTemperatureC, math.Inf(-1), false},
		{Metric("wind_kmh"), 5, false},
		{Metric(""), 0, false},
	}
	for _, tt := range tests {
		err := ValidateValue(tt.metric, tt.value)
		if (err == nil) != tt.ok {
			t.Errorf("ValidateValue(%q, %v) = %v, want ok=%v", tt.metric, tt.value, err, tt.ok)
		}
		if err != nil && apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("ValidateValue(%q, %v) kind = %v, want invalid", tt.metric, tt.value, apperr.KindOf(err))
		}
	}
}

func TestValidateValueCodes(t *testing.T) {
	cases := []struct {
		metric Metric
		value  float64
		code   string
	}{
		{Metric("nope"), 1, "metric_unknown"},
		{MetricTemperatureC, math.NaN(), "metric_value_invalid"},
		{MetricTemperatureC, 1000, "metric_out_of_range"},
	}
	for _, c := range cases {
		if got := apperr.CodeOf(ValidateValue(c.metric, c.value)); got != c.code {
			t.Errorf("ValidateValue(%q, %v) code = %q, want %q", c.metric, c.value, got, c.code)
		}
	}
}

func TestAllMetricsAreKnownAndCopied(t *testing.T) {
	all := AllMetrics()
	if len(all) != 7 {
		t.Fatalf("AllMetrics() has %d entries, want 7", len(all))
	}
	for _, m := range all {
		if !Known(m) {
			t.Errorf("%q should be known", m)
		}
	}
	all[0] = Metric("tampered")
	if AllMetrics()[0] == Metric("tampered") {
		t.Fatal("AllMetrics() must return a copy")
	}
	if Known(Metric("tampered")) {
		t.Fatal("unknown metric reported as known")
	}
}
