package pgstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// LatestSample returns the newest sample of device by (boot, sequence), which
// is the live state: an older record that arrives late never wins, whatever
// the clocks say. It looks only at the raw window, and returns KindNotFound
// with code reading_not_found when there is no sample.
func (st *Store) LatestSample(ctx context.Context, device devices.DeviceID) (telemetry.Sample, error) {
	if err := device.Validate(); err != nil {
		return telemetry.Sample{}, err
	}

	row := st.pool.QueryRow(ctx, `
		SELECT boot, seq, device_time, received_at, clock_synced, calibration_version, simulated,
		       temperature_c, humidity_pct, pressure_hpa, dew_point_c,
		       soil_moisture_pct, rain_mm, battery_v, faulted_metrics
		FROM telemetry_samples
		WHERE device_id = $1
		ORDER BY boot DESC, seq DESC
		LIMIT 1`, string(device))

	var boot, seq, calibration int64
	var deviceTime, receivedAt time.Time
	var synced, simulated bool
	var temperature, humidity, pressure, dewPoint, soil, rain, battery *float64
	var faulted []string

	err := row.Scan(&boot, &seq, &deviceTime, &receivedAt, &synced, &calibration, &simulated,
		&temperature, &humidity, &pressure, &dewPoint, &soil, &rain, &battery, &faulted)
	if errors.Is(err, pgx.ErrNoRows) {
		return telemetry.Sample{}, apperr.New(apperr.KindNotFound, "reading_not_found", "this station has not reported yet")
	}
	if err != nil {
		return telemetry.Sample{}, postgres.MapError(err)
	}

	s := telemetry.Sample{
		Key:                telemetry.RecordKey{Device: device, Boot: uint32(boot), Seq: uint64(seq)},
		DeviceTime:         deviceTime.UTC(),
		ReceivedAt:         receivedAt.UTC(),
		ClockSynced:        synced,
		CalibrationVersion: uint32(calibration),
		Simulated:          simulated,
		Values:             make(map[telemetry.Metric]float64),
	}
	put(s.Values, telemetry.MetricTemperatureC, temperature)
	put(s.Values, telemetry.MetricHumidityPct, humidity)
	put(s.Values, telemetry.MetricPressureHPa, pressure)
	put(s.Values, telemetry.MetricDewPointC, dewPoint)
	put(s.Values, telemetry.MetricSoilMoisturePct, soil)
	put(s.Values, telemetry.MetricRainMM, rain)
	put(s.Values, telemetry.MetricBatteryV, battery)
	if len(faulted) > 0 {
		s.Faulted = make(map[telemetry.Metric]bool, len(faulted))
		for _, m := range faulted {
			s.Faulted[telemetry.Metric(m)] = true
		}
	}
	return s, nil
}
