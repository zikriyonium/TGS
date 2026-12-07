// Package pgstore is the PostgreSQL implementation of the API's data access.
package pgstore

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/api"
	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/stations"
	stationspg "github.com/zikriyonium/TGS/internal/stations/pgstore"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
	tspg "github.com/zikriyonium/TGS/internal/timeseries/pgstore"
)

// Store implements api.Reader and api.PushTokens on PostgreSQL.
type Store struct {
	pool     *pgxpool.Pool
	stations *stationspg.Store
	series   *tspg.Store
}

var _ api.Reader = (*Store)(nil)

var _ api.PushTokens = (*Store)(nil)

// New creates a Store on pool.
func New(pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	st, err := stationspg.New(pool)
	if err != nil {
		return nil, err
	}
	series, err := tspg.New(pool)
	if err != nil {
		return nil, err
	}
	return &Store{pool: pool, stations: st, series: series}, nil
}

// ListStations implements api.Reader.
func (s *Store) ListStations(ctx context.Context, scope api.StationScope, afterCode string, limit int) ([]stations.Station, error) {
	ids := make([]string, 0, len(scope.IDs))
	for _, id := range scope.IDs {
		ids = append(ids, id.String())
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id::text, code, name, village, district, state, created_at, closed_at
		FROM stations
		WHERE ($1::boolean OR id = ANY($2::text[]::uuid[])) AND code > $3
		ORDER BY code
		LIMIT $4`, scope.All, ids, afterCode, limit)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []stations.Station
	for rows.Next() {
		var idText, code, name, village, district, state string
		var created time.Time
		var closed *time.Time
		if err := rows.Scan(&idText, &code, &name, &village, &district, &state, &created, &closed); err != nil {
			return nil, postgres.MapError(err)
		}
		id, err := stations.ParseStationID(idText)
		if err != nil {
			return nil, apperr.Wrap(apperr.KindInternal, "station_id_corrupt", "stored station ID is not valid", err)
		}
		st := stations.Station{
			ID:        id,
			Code:      stations.StationCode(code),
			Name:      name,
			Village:   village,
			District:  district,
			State:     state,
			CreatedAt: created.UTC(),
		}
		if closed != nil {
			st.ClosedAt = closed.UTC()
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}

// GetStation implements api.Reader.
func (s *Store) GetStation(ctx context.Context, id stations.StationID) (stations.Station, error) {
	return s.stations.GetByID(ctx, id)
}

// LatestSample implements api.Reader. The device that served the station
// last is the one whose newest record counts.
func (s *Store) LatestSample(ctx context.Context, id stations.StationID) (telemetry.Sample, error) {
	bindings, err := s.stations.Bindings(ctx, id)
	if err != nil {
		return telemetry.Sample{}, err
	}
	if len(bindings) == 0 {
		return telemetry.Sample{}, apperr.New(apperr.KindNotFound, "reading_not_found", "this station has not reported yet")
	}
	return s.series.LatestSample(ctx, bindings[len(bindings)-1].DeviceID)
}

// Completeness24h implements api.Reader.
func (s *Store) Completeness24h(ctx context.Context, id stations.StationID, now time.Time) (float64, bool, error) {
	var samples, expected int64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(sum(a.sample_count), 0), COALESCE(sum(a.expected_count), 0)
		FROM telemetry_aggregates a
		JOIN station_device_bindings b
		  ON b.device_id = a.device_id
		 AND b.station_id = $1::text::uuid
		 AND a.window_start >= b.valid_from
		 AND (b.valid_to IS NULL OR a.window_start < b.valid_to)
		WHERE a.granularity = 'hour' AND a.window_start >= $2 AND a.window_start < $3`,
		id.String(), now.Add(-24*time.Hour), now).Scan(&samples, &expected)
	if err != nil {
		return 0, false, postgres.MapError(err)
	}
	if expected == 0 {
		return 0, false, nil
	}
	return math.Min(1, float64(samples)/float64(expected)), true, nil
}

type statsJSON struct {
	Count int     `json:"count"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Mean  float64 `json:"mean"`
}

// History implements api.Reader. An aggregate belongs to the station if its
// device was bound to the station when the window started, so each window
// appears once even when the device was replaced.
func (s *Store) History(ctx context.Context, id stations.StationID, g timeseries.Granularity, from, to time.Time, limit int) ([]telemetry.Aggregate, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.device_id, a.window_start, a.window_end, a.sample_count, a.expected_count,
		       a.completeness, a.partial, a.unsynced_samples, a.rejected_samples, a.simulated,
		       a.calibration_versions, a.rain_total_mm, a.metrics::text
		FROM telemetry_aggregates a
		JOIN station_device_bindings b
		  ON b.device_id = a.device_id
		 AND b.station_id = $1::text::uuid
		 AND a.window_start >= b.valid_from
		 AND (b.valid_to IS NULL OR a.window_start < b.valid_to)
		WHERE a.granularity = $2 AND a.window_start >= $3 AND a.window_start < $4
		ORDER BY a.window_start
		LIMIT $5`, id.String(), string(g), from, to, limit)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []telemetry.Aggregate
	for rows.Next() {
		var device string
		var start, end time.Time
		var sampleCount, expectedCount, unsynced, rejected int
		var completeness, rain float64
		var partial, simulated bool
		var versions []int64
		var metricsText string

		err := rows.Scan(&device, &start, &end, &sampleCount, &expectedCount, &completeness, &partial,
			&unsynced, &rejected, &simulated, &versions, &rain, &metricsText)
		if err != nil {
			return nil, postgres.MapError(err)
		}

		var decoded map[string]statsJSON
		if err := json.Unmarshal([]byte(metricsText), &decoded); err != nil {
			return nil, apperr.Wrap(apperr.KindInternal, "aggregate_decode_failed", "stored aggregate metrics are not valid", err)
		}
		metrics := make(map[telemetry.Metric]telemetry.MetricStats, len(decoded))
		for name, st := range decoded {
			metrics[telemetry.Metric(name)] = telemetry.MetricStats{Count: st.Count, Min: st.Min, Max: st.Max, Mean: st.Mean}
		}
		calibration := make([]uint32, 0, len(versions))
		for _, v := range versions {
			calibration = append(calibration, uint32(v))
		}

		out = append(out, telemetry.Aggregate{
			Device:              devicesID(device),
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

func devicesID(s string) devices.DeviceID { return devices.DeviceID(s) }
