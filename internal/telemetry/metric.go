package telemetry

import (
	"fmt"
	"math"
	"slices"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// Metric names a measured or derived quantity carried by a Sample.
type Metric string

// Metrics of the core tower (original document, sections 7.2 and 8.3).
const MetricTemperatureC Metric = "temperature_c"

const MetricHumidityPct Metric = "humidity_pct"

const MetricPressureHPa Metric = "pressure_hpa"

const MetricDewPointC Metric = "dew_point_c"

const MetricSoilMoisturePct Metric = "soil_moisture_pct"

// MetricRainMM is the rain that fell since the previous sample, in
// millimetres. The exact firmware semantics are still to be confirmed.
const MetricRainMM Metric = "rain_mm"

const MetricBatteryV Metric = "battery_v"

var allMetrics = []Metric{
	MetricTemperatureC,
	MetricHumidityPct,
	MetricPressureHPa,
	MetricDewPointC,
	MetricSoilMoisturePct,
	MetricRainMM,
	MetricBatteryV,
}

// AllMetrics returns every known metric.
func AllMetrics() []Metric {
	return slices.Clone(allMetrics)
}

// Known reports whether m is a known metric.
func Known(m Metric) bool {
	_, _, ok := rangeOf(m)
	return ok
}

// rangeOf returns the physically plausible range of a metric. These are
// plausibility limits for catching garbage values, not sensor tolerances,
// and are PROPOSED values awaiting confirmation against the sensor data
// sheets.
func rangeOf(m Metric) (lo, hi float64, ok bool) {
	switch m {
	case MetricTemperatureC:
		return -40, 85, true
	case MetricHumidityPct:
		return 0, 100, true
	case MetricPressureHPa:
		return 300, 1100, true
	case MetricDewPointC:
		return -80, 85, true
	case MetricSoilMoisturePct:
		return 0, 100, true
	case MetricRainMM:
		return 0, 500, true
	case MetricBatteryV:
		return 0, 30, true
	default:
		return 0, 0, false
	}
}

// ValidateValue reports whether v is a finite, plausible value for m.
func ValidateValue(m Metric, v float64) error {
	lo, hi, ok := rangeOf(m)
	if !ok {
		return apperr.New(apperr.KindInvalid, "metric_unknown", "unknown metric")
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return apperr.New(apperr.KindInvalid, "metric_value_invalid",
			fmt.Sprintf("%s must be a finite number", m))
	}
	if v < lo || v > hi {
		return apperr.New(apperr.KindInvalid, "metric_out_of_range",
			fmt.Sprintf("%s must be between %g and %g", m, lo, hi))
	}
	return nil
}
