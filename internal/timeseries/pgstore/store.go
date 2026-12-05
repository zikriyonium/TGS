// Package pgstore implements timeseries.Store on PostgreSQL.
//
// Raw samples live in daily range partitions (see migration 0002). The
// partitions must exist before data arrives: run EnsurePartitions ahead of
// time. A sample whose day has no partition fails with an unavailable error
// (database_partition_missing), so the sender retries instead of losing it.
//
// Samples are always inserted through the insert_telemetry_sample() database
// function, which enforces exactly-once storage per (device, boot, seq).
package pgstore

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

// Store is a PostgreSQL-backed timeseries.Store.
type Store struct {
	pool *pgxpool.Pool
}

var _ timeseries.Store = (*Store)(nil)

// New creates a Store on pool.
func New(pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	return &Store{pool: pool}, nil
}

// InsertSample stores s unless a sample with the same key already exists.
func (st *Store) InsertSample(ctx context.Context, s telemetry.Sample) (bool, error) {
	if err := timeseries.ValidateSampleForStorage(s); err != nil {
		return false, err
	}

	faulted := make([]string, 0, len(s.Faulted))
	for m, isFaulted := range s.Faulted {
		if isFaulted {
			faulted = append(faulted, string(m))
		}
	}
	slices.Sort(faulted)

	var inserted bool
	err := st.pool.QueryRow(ctx, `
		SELECT insert_telemetry_sample(
			$1::text, $2::bigint, $3::bigint, $4::timestamptz, $5::timestamptz,
			$6::boolean, $7::bigint, $8::boolean,
			$9::double precision, $10::double precision, $11::double precision,
			$12::double precision, $13::double precision, $14::double precision,
			$15::double precision, $16::text[])`,
		string(s.Key.Device), int64(s.Key.Boot), int64(s.Key.Seq), s.DeviceTime, s.ReceivedAt,
		s.ClockSynced, int64(s.CalibrationVersion), s.Simulated,
		pick(s.Values, telemetry.MetricTemperatureC),
		pick(s.Values, telemetry.MetricHumidityPct),
		pick(s.Values, telemetry.MetricPressureHPa),
		pick(s.Values, telemetry.MetricDewPointC),
		pick(s.Values, telemetry.MetricSoilMoisturePct),
		pick(s.Values, telemetry.MetricRainMM),
		pick(s.Values, telemetry.MetricBatteryV),
		faulted,
	).Scan(&inserted)
	if err != nil {
		return false, mapInsertError(err)
	}
	return inserted, nil
}

// SyncedSamples returns the samples of device with a synchronised clock whose
// device time is in [from, to), oldest first.
func (st *Store) SyncedSamples(ctx context.Context, device devices.DeviceID, from, to time.Time, limit int) ([]telemetry.Sample, bool, error) {
	if err := device.Validate(); err != nil {
		return nil, false, err
	}
	if !to.After(from) {
		return nil, false, apperr.New(apperr.KindInvalid, "time_range_invalid", "time range must end after it starts")
	}
	if limit < 1 {
		return nil, false, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be at least 1")
	}

	rows, err := st.pool.Query(ctx, `
		SELECT boot, seq, device_time, received_at, clock_synced, calibration_version, simulated,
		       temperature_c, humidity_pct, pressure_hpa, dew_point_c,
		       soil_moisture_pct, rain_mm, battery_v, faulted_metrics
		FROM telemetry_samples
		WHERE device_id = $1 AND clock_synced AND device_time >= $2 AND device_time < $3
		ORDER BY device_time, boot, seq
		LIMIT $4`, string(device), from, to, limit+1)
	if err != nil {
		return nil, false, postgres.MapError(err)
	}
	defer rows.Close()

	var out []telemetry.Sample
	for rows.Next() {
		var boot, seq, calibration int64
		var deviceTime, receivedAt time.Time
		var synced, simulated bool
		var temperature, humidity, pressure, dewPoint, soil, rain, battery *float64
		var faulted []string

		err := rows.Scan(&boot, &seq, &deviceTime, &receivedAt, &synced, &calibration, &simulated,
			&temperature, &humidity, &pressure, &dewPoint, &soil, &rain, &battery, &faulted)
		if err != nil {
			return nil, false, postgres.MapError(err)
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
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, false, postgres.MapError(err)
	}

	truncated := len(out) > limit
	if truncated {
		out = out[:limit]
	}
	return out, truncated, nil
}

type statsJSON struct {
	Count int     `json:"count"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Mean  float64 `json:"mean"`
}

// PutAggregate stores or replaces an aggregate.
func (st *Store) PutAggregate(ctx context.Context, g timeseries.Granularity, a telemetry.Aggregate) error {
	if err := timeseries.ValidateAggregate(g, a); err != nil {
		return err
	}

	metrics := make(map[string]statsJSON, len(a.Metrics))
	for m, s := range a.Metrics {
		metrics[string(m)] = statsJSON{Count: s.Count, Min: s.Min, Max: s.Max, Mean: s.Mean}
	}
	raw, err := json.Marshal(metrics)
	if err != nil {
		return apperr.Wrap(apperr.KindInternal, "aggregate_encode_failed", "could not encode aggregate metrics", err)
	}
	versions := make([]int64, 0, len(a.CalibrationVersions))
	for _, v := range a.CalibrationVersions {
		versions = append(versions, int64(v))
	}

	_, err = st.pool.Exec(ctx, `
		INSERT INTO telemetry_aggregates (
			device_id, granularity, window_start, window_end, sample_count, expected_count,
			completeness, partial, unsynced_samples, rejected_samples, simulated,
			calibration_versions, rain_total_mm, metrics, computed_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::bigint[], $13, $14::text::jsonb, now())
		ON CONFLICT (device_id, granularity, window_start) DO UPDATE SET
			window_end = EXCLUDED.window_end,
			sample_count = EXCLUDED.sample_count,
			expected_count = EXCLUDED.expected_count,
			completeness = EXCLUDED.completeness,
			partial = EXCLUDED.partial,
			unsynced_samples = EXCLUDED.unsynced_samples,
			rejected_samples = EXCLUDED.rejected_samples,
			simulated = EXCLUDED.simulated,
			calibration_versions = EXCLUDED.calibration_versions,
			rain_total_mm = EXCLUDED.rain_total_mm,
			metrics = EXCLUDED.metrics,
			computed_at = now()`,
		string(a.Device), string(g), a.Start, a.End, a.SampleCount, a.ExpectedCount,
		a.Completeness, a.Partial, a.UnsyncedSamples, a.RejectedSamples, a.Simulated,
		versions, a.RainTotalMM, string(raw))
	if err != nil {
		return mapInsertError(err)
	}
	return nil
}

// Aggregates returns the aggregates whose window starts in [from, to).
func (st *Store) Aggregates(ctx context.Context, device devices.DeviceID, g timeseries.Granularity, from, to time.Time) ([]telemetry.Aggregate, error) {
	if !g.Valid() {
		return nil, apperr.New(apperr.KindInvalid, "granularity_invalid", "granularity must be hour or day")
	}
	if err := device.Validate(); err != nil {
		return nil, err
	}
	if !to.After(from) {
		return nil, apperr.New(apperr.KindInvalid, "time_range_invalid", "time range must end after it starts")
	}

	rows, err := st.pool.Query(ctx, `
		SELECT window_start, window_end, sample_count, expected_count, completeness, partial,
		       unsynced_samples, rejected_samples, simulated, calibration_versions,
		       rain_total_mm, metrics::text
		FROM telemetry_aggregates
		WHERE device_id = $1 AND granularity = $2 AND window_start >= $3 AND window_start < $4
		ORDER BY window_start`, string(device), string(g), from, to)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []telemetry.Aggregate
	for rows.Next() {
		var start, end time.Time
		var sampleCount, expectedCount, unsynced, rejected int
		var completeness, rain float64
		var partial, simulated bool
		var versions []int64
		var metricsText string

		err := rows.Scan(&start, &end, &sampleCount, &expectedCount, &completeness, &partial,
			&unsynced, &rejected, &simulated, &versions, &rain, &metricsText)
		if err != nil {
			return nil, postgres.MapError(err)
		}

		var decoded map[string]statsJSON
		if err := json.Unmarshal([]byte(metricsText), &decoded); err != nil {
			return nil, apperr.Wrap(apperr.KindInternal, "aggregate_decode_failed", "stored aggregate metrics are not valid", err)
		}
		metrics := make(map[telemetry.Metric]telemetry.MetricStats, len(decoded))
		for name, s := range decoded {
			metrics[telemetry.Metric(name)] = telemetry.MetricStats{Count: s.Count, Min: s.Min, Max: s.Max, Mean: s.Mean}
		}
		calibration := make([]uint32, 0, len(versions))
		for _, v := range versions {
			calibration = append(calibration, uint32(v))
		}

		out = append(out, telemetry.Aggregate{
			Device:              device,
			Start:               start.UTC(),
			End:                 end.UTC(),
			SampleCount:         sampleCount,
			ExpectedCount:       expectedCount,
			Completeness:        completeness,
			Partial:             partial,
			UnsyncedSamples:     unsynced,
			RejectedSamples:     rejected,
			Simulated:           simulated,
			CalibrationVersions: calibration,
			Metrics:             metrics,
			RainTotalMM:         rain,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}

// PurgeSamplesBefore deletes the raw samples received before cutoff and
// returns how many there were. It counts the rows first, which is expensive on
// a large table: the production retention job should use DropPartitionsBefore.
func (st *Store) PurgeSamplesBefore(ctx context.Context, cutoff time.Time) (int, error) {
	var deleted int64
	err := postgres.Tx(ctx, st.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM telemetry_samples WHERE received_at < $1`, cutoff).Scan(&deleted); err != nil {
			return err
		}
		var dropped int
		if err := tx.QueryRow(ctx, `SELECT drop_telemetry_partitions_before(($1::timestamptz AT TIME ZONE 'UTC')::date)`, cutoff).Scan(&dropped); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM telemetry_samples WHERE received_at < $1`, cutoff)
		return err
	})
	if err != nil {
		return 0, err
	}
	return int(deleted), nil
}

// DropPartitionsBefore drops every daily partition whose UTC day is before the
// UTC day of cutoff and returns how many were dropped. It does not count rows,
// so it is cheap. Use it with timeseries.RawCutoff for retention.
func (st *Store) DropPartitionsBefore(ctx context.Context, cutoff time.Time) (int, error) {
	var dropped int
	err := st.pool.QueryRow(ctx,
		`SELECT drop_telemetry_partitions_before(($1::timestamptz AT TIME ZONE 'UTC')::date)`, cutoff).Scan(&dropped)
	if err != nil {
		return 0, postgres.MapError(err)
	}
	return dropped, nil
}

// EnsurePartitions creates the daily partitions for days days starting at the
// UTC day of from and returns how many were created. Existing partitions are
// left alone. Run it ahead of time, for example daily for the next 7 days.
func (st *Store) EnsurePartitions(ctx context.Context, from time.Time, days int) (int, error) {
	var created int
	err := st.pool.QueryRow(ctx,
		`SELECT ensure_telemetry_partitions(($1::timestamptz AT TIME ZONE 'UTC')::date, $2::integer)`, from, days).Scan(&created)
	if err != nil {
		return 0, postgres.MapError(err)
	}
	return created, nil
}

func pick(values map[telemetry.Metric]float64, m telemetry.Metric) *float64 {
	v, ok := values[m]
	if !ok {
		return nil
	}
	return &v
}

func put(values map[telemetry.Metric]float64, m telemetry.Metric, v *float64) {
	if v != nil {
		values[m] = *v
	}
}

func mapInsertError(err error) error {
	if postgres.SQLState(err) == "23503" {
		return apperr.Wrap(apperr.KindNotFound, "device_not_registered", "the device is not registered", err)
	}
	return postgres.MapError(err)
}
