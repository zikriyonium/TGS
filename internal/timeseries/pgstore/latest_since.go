package pgstore

import (
	"context"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// latestLookback is how far before receivedSince a device's newest record is
// looked for. Without it a late backlog record, received recently but older
// than the newest one, would be mistaken for the newest. It also keeps the
// query on the most recent partitions.
const latestLookback = time.Hour

// LatestSamplesSince returns, ordered by device ID, the newest record (by boot
// counter and sequence) of every device whose newest record was received at or
// after receivedSince.
func (st *Store) LatestSamplesSince(ctx context.Context, receivedSince time.Time) ([]telemetry.Sample, error) {
	rows, err := st.pool.Query(ctx, `
		SELECT DISTINCT ON (device_id)
		       device_id, boot, seq, device_time, received_at, clock_synced, calibration_version, simulated,
		       temperature_c, humidity_pct, pressure_hpa, dew_point_c,
		       soil_moisture_pct, rain_mm, battery_v, faulted_metrics
		FROM telemetry_samples
		WHERE received_at >= $1
		ORDER BY device_id, boot DESC, seq DESC`, receivedSince.Add(-latestLookback))
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []telemetry.Sample
	for rows.Next() {
		var device string
		var boot, seq, calibration int64
		var deviceTime, receivedAt time.Time
		var synced, simulated bool
		var temperature, humidity, pressure, dewPoint, soil, rain, battery *float64
		var faulted []string

		err := rows.Scan(&device, &boot, &seq, &deviceTime, &receivedAt, &synced, &calibration, &simulated,
			&temperature, &humidity, &pressure, &dewPoint, &soil, &rain, &battery, &faulted)
		if err != nil {
			return nil, postgres.MapError(err)
		}
		if receivedAt.Before(receivedSince) {
			continue
		}

		s := telemetry.Sample{
			Key:                telemetry.RecordKey{Device: devices.DeviceID(device), Boot: uint32(boot), Seq: uint64(seq)},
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
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}
