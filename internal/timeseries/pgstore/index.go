package pgstore

import (
	"context"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

var _ timeseries.SampleIndex = (*Store)(nil)

// RecentDeviceRanges implements timeseries.SampleIndex. The condition on
// received_at, the partition key, keeps the query on the recent partitions.
func (st *Store) RecentDeviceRanges(ctx context.Context, receivedSince time.Time) ([]timeseries.DeviceRange, error) {
	rows, err := st.pool.Query(ctx, `
		SELECT device_id, min(device_time), max(device_time)
		FROM telemetry_samples
		WHERE received_at >= $1 AND clock_synced
		GROUP BY device_id
		ORDER BY device_id`, receivedSince)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []timeseries.DeviceRange
	for rows.Next() {
		var device string
		var from, to time.Time
		if err := rows.Scan(&device, &from, &to); err != nil {
			return nil, postgres.MapError(err)
		}
		out = append(out, timeseries.DeviceRange{Device: devices.DeviceID(device), From: from.UTC(), To: to.UTC()})
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}

// DevicesWithSamples implements timeseries.SampleIndex. A sample is received
// after it was written, so the search starts a day before from; that bound
// also lets PostgreSQL skip old partitions.
func (st *Store) DevicesWithSamples(ctx context.Context, from, to time.Time) ([]devices.DeviceID, error) {
	if !to.After(from) {
		return nil, apperr.New(apperr.KindInvalid, "time_range_invalid", "time range must end after it starts")
	}

	rows, err := st.pool.Query(ctx, `
		SELECT DISTINCT device_id
		FROM telemetry_samples
		WHERE received_at >= $1 AND clock_synced AND device_time >= $2 AND device_time < $3
		ORDER BY device_id`, from.Add(-24*time.Hour), from, to)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []devices.DeviceID
	for rows.Next() {
		var device string
		if err := rows.Scan(&device); err != nil {
			return nil, postgres.MapError(err)
		}
		out = append(out, devices.DeviceID(device))
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}
