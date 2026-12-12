package notify

import (
	"fmt"
	"strconv"
	"time"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/push"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// DefaultTTL is how long the push service may keep trying while the phone is
// off. An alert older than this is no longer news.
const DefaultTTL = 6 * time.Hour

type metricInfo struct {
	label    string
	unit     string
	decimals int
}

func infoOf(m telemetry.Metric) metricInfo {
	switch m {
	case telemetry.MetricTemperatureC:
		return metricInfo{label: "Temperature", unit: " °C", decimals: 1}
	case telemetry.MetricHumidityPct:
		return metricInfo{label: "Humidity", unit: "%", decimals: 1}
	case telemetry.MetricPressureHPa:
		return metricInfo{label: "Air pressure", unit: " hPa", decimals: 1}
	case telemetry.MetricDewPointC:
		return metricInfo{label: "Dew point", unit: " °C", decimals: 1}
	case telemetry.MetricSoilMoisturePct:
		return metricInfo{label: "Soil moisture", unit: "%", decimals: 1}
	case telemetry.MetricRainMM:
		return metricInfo{label: "Rainfall", unit: " mm", decimals: 1}
	case telemetry.MetricBatteryV:
		return metricInfo{label: "Station battery", unit: " V", decimals: 2}
	default:
		return metricInfo{label: string(m), decimals: 1}
	}
}

func severityLabel(s alerts.Severity) string {
	switch s {
	case alerts.SeverityCritical:
		return "Critical"
	case alerts.SeverityWarning:
		return "Warning"
	default:
		return "Info"
	}
}

// BuildMessage words the notification. It contains the station's name and the
// reading, nothing about people, and not the push token except as the
// recipient.
func BuildMessage(p Pending) push.Message {
	info := infoOf(p.Metric)
	side := "above"
	if p.Direction == alerts.Below {
		side = "below"
	}

	body := fmt.Sprintf("%s is %s the safe level: %s%s",
		info.label, side, strconv.FormatFloat(p.Value, 'f', info.decimals, 64), info.unit)
	if p.EventKind == alerts.EventEscalated {
		body = "Getting worse. " + body
	}

	return push.Message{
		Token: p.Token,
		Title: fmt.Sprintf("%s alert at %s", severityLabel(p.Severity), p.StationName),
		Body:  body,
		Data: map[string]string{
			"type":       "alert",
			"event":      p.EventKind,
			"alert_id":   p.AlertID,
			"station_id": p.StationID,
			"severity":   string(p.Severity),
			"metric":     string(p.Metric),
		},
		TTL: DefaultTTL,
	}
}
