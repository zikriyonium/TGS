package pgstore

import (
	"context"
	"time"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

var _ alerts.OverrideStore = (*Store)(nil)

// Overrides implements alerts.OverrideSource. The result is ordered by metric
// and direction.
func (s *Store) Overrides(ctx context.Context, station stations.StationID) ([]alerts.Override, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT metric, direction, disabled, critical_limit, warning_limit, hysteresis, updated_at, updated_by
		FROM alert_rules
		WHERE station_id = $1::text::uuid
		ORDER BY metric, direction`, station.String())
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []alerts.Override
	for rows.Next() {
		var metric, direction, by string
		var disabled bool
		var critical, warning, hysteresis *float64
		var updated time.Time
		if err := rows.Scan(&metric, &direction, &disabled, &critical, &warning, &hysteresis, &updated, &by); err != nil {
			return nil, postgres.MapError(err)
		}
		out = append(out, alerts.Override{
			Metric:     telemetry.Metric(metric),
			Direction:  alerts.Direction(direction),
			Disabled:   disabled,
			Critical:   critical,
			Warning:    warning,
			Hysteresis: hysteresis,
			UpdatedAt:  updated.UTC(),
			UpdatedBy:  by,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}

// PutOverride implements alerts.OverrideStore.
func (s *Store) PutOverride(ctx context.Context, station stations.StationID, o alerts.Override) error {
	if err := o.Validate(); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO alert_rules (station_id, metric, direction, disabled, critical_limit, warning_limit, hysteresis, updated_at, updated_by)
		VALUES ($1::text::uuid, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (station_id, metric, direction) DO UPDATE SET
			disabled = EXCLUDED.disabled,
			critical_limit = EXCLUDED.critical_limit,
			warning_limit = EXCLUDED.warning_limit,
			hysteresis = EXCLUDED.hysteresis,
			updated_at = EXCLUDED.updated_at,
			updated_by = EXCLUDED.updated_by`,
		station.String(), string(o.Metric), string(o.Direction), o.Disabled, o.Critical, o.Warning, o.Hysteresis,
		o.UpdatedAt.UTC(), o.UpdatedBy)
	if err != nil {
		if postgres.SQLState(err) == "23503" {
			return apperr.Wrap(apperr.KindNotFound, "station_not_found", "station not found", err)
		}
		return postgres.MapError(err)
	}
	return nil
}

// DeleteOverride implements alerts.OverrideStore.
func (s *Store) DeleteOverride(ctx context.Context, station stations.StationID, metric telemetry.Metric, direction alerts.Direction) error {
	_, err := s.pool.Exec(ctx, `
		DELETE FROM alert_rules
		WHERE station_id = $1::text::uuid AND metric = $2 AND direction = $3`,
		station.String(), string(metric), string(direction))
	if err != nil {
		return postgres.MapError(err)
	}
	return nil
}
