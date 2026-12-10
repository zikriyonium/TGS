// Package pgstore is the PostgreSQL implementation of alerts.Store.
package pgstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

const columns = `id::text, station_id::text, device_id, metric, direction, severity, value, limit_value, simulated,
	raised_at, updated_at, cleared_at, acknowledged_at, acknowledged_by`

// Store keeps alerts in PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

var _ alerts.Store = (*Store)(nil)

// New creates a Store on pool.
func New(pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	return &Store{pool: pool}, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanAlert(row scanner) (alerts.Alert, error) {
	var id, stationText, device, metric, direction, severity string
	var value, limit float64
	var simulated bool
	var raised, updated time.Time
	var cleared, acked *time.Time
	var ackedBy *string

	err := row.Scan(&id, &stationText, &device, &metric, &direction, &severity, &value, &limit, &simulated,
		&raised, &updated, &cleared, &acked, &ackedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return alerts.Alert{}, alerts.NotFound()
	}
	if err != nil {
		return alerts.Alert{}, postgres.MapError(err)
	}
	station, err := stations.ParseStationID(stationText)
	if err != nil {
		return alerts.Alert{}, apperr.Wrap(apperr.KindInternal, "station_id_corrupt", "stored station ID is not valid", err)
	}

	a := alerts.Alert{
		ID:        id,
		Station:   station,
		Device:    devices.DeviceID(device),
		Metric:    telemetry.Metric(metric),
		Direction: alerts.Direction(direction),
		Severity:  alerts.Severity(severity),
		Value:     value,
		Limit:     limit,
		Simulated: simulated,
		RaisedAt:  raised.UTC(),
		UpdatedAt: updated.UTC(),
	}
	if cleared != nil {
		a.ClearedAt = cleared.UTC()
	}
	if acked != nil {
		a.AcknowledgedAt = acked.UTC()
	}
	if ackedBy != nil {
		a.AcknowledgedBy = *ackedBy
	}
	return a, nil
}

func insertEvent(ctx context.Context, tx pgx.Tx, a alerts.Alert, kind string, at time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO alert_events (alert_id, kind, severity, value, simulated, occurred_at)
		VALUES ($1::text::uuid, $2, $3, $4, $5, $6)`,
		a.ID, kind, string(a.Severity), a.Value, a.Simulated, at)
	return err
}

func lockAlert(ctx context.Context, tx pgx.Tx, id string) (alerts.Alert, error) {
	return scanAlert(tx.QueryRow(ctx, `SELECT `+columns+` FROM alerts WHERE id = $1::text::uuid FOR UPDATE`, id))
}

// FindOpen implements alerts.Store.
func (s *Store) FindOpen(ctx context.Context, station stations.StationID, metric telemetry.Metric, direction alerts.Direction) (alerts.Alert, bool, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT `+columns+`
		FROM alerts
		WHERE station_id = $1::text::uuid AND metric = $2 AND direction = $3 AND cleared_at IS NULL`,
		station.String(), string(metric), string(direction))
	a, err := scanAlert(row)
	if err != nil {
		if apperr.CodeOf(err) == "alert_not_found" {
			return alerts.Alert{}, false, nil
		}
		return alerts.Alert{}, false, err
	}
	return a, true, nil
}

// Raise implements alerts.Store.
func (s *Store) Raise(ctx context.Context, n alerts.NewAlert) (alerts.Alert, error) {
	if err := n.Validate(); err != nil {
		return alerts.Alert{}, err
	}

	var out alerts.Alert
	err := postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		var latest *time.Time
		if err := tx.QueryRow(ctx, `SELECT max(raised_at) FROM alerts WHERE station_id = $1::text::uuid`, n.Station.String()).Scan(&latest); err != nil {
			return err
		}
		at := n.At.UTC().Truncate(time.Microsecond)
		if latest != nil {
			if floor := latest.UTC().Add(time.Microsecond); at.Before(floor) {
				at = floor
			}
		}

		a, err := scanAlert(tx.QueryRow(ctx, `
			INSERT INTO alerts (station_id, device_id, metric, direction, severity, value, limit_value, simulated, raised_at, updated_at)
			VALUES ($1::text::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $9)
			RETURNING `+columns,
			n.Station.String(), string(n.Device), string(n.Metric), string(n.Direction), string(n.Severity),
			n.Value, n.Limit, n.Simulated, at))
		if err != nil {
			return err
		}
		if err := insertEvent(ctx, tx, a, alerts.EventRaised, at); err != nil {
			return err
		}
		out = a
		return nil
	})
	if err != nil {
		switch postgres.Constraint(err) {
		case "alerts_open_unique":
			return alerts.Alert{}, apperr.Wrap(apperr.KindConflict, "alert_exists", "an alert is already open for this metric", err)
		case "alerts_station_raised_unique":
			return alerts.Alert{}, apperr.Wrap(apperr.KindUnavailable, "alert_busy", "another alert was raised at the same moment, try again", err)
		}
		return alerts.Alert{}, err
	}
	return out, nil
}

// Update implements alerts.Store.
func (s *Store) Update(ctx context.Context, id string, severity alerts.Severity, limit, value float64, at time.Time) (alerts.Alert, error) {
	if !severity.Valid() || !finite(limit) || !finite(value) {
		return alerts.Alert{}, apperr.New(apperr.KindInvalid, "alert_invalid", "the severity, limit and value are not valid")
	}

	var out alerts.Alert
	err := postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		current, err := lockAlert(ctx, tx, id)
		if err != nil {
			return err
		}
		if !current.Open() {
			return apperr.New(apperr.KindConflict, "alert_cleared", "the alert has already cleared")
		}

		next, err := scanAlert(tx.QueryRow(ctx, `
			UPDATE alerts
			SET severity = $2, limit_value = $3, value = $4, updated_at = GREATEST($5::timestamptz, raised_at)
			WHERE id = $1::text::uuid
			RETURNING `+columns,
			id, string(severity), limit, value, at.UTC().Truncate(time.Microsecond)))
		if err != nil {
			return err
		}

		switch {
		case next.Severity.Rank() > current.Severity.Rank():
			err = insertEvent(ctx, tx, next, alerts.EventEscalated, next.UpdatedAt)
		case next.Severity.Rank() < current.Severity.Rank():
			err = insertEvent(ctx, tx, next, alerts.EventDeescalated, next.UpdatedAt)
		}
		if err != nil {
			return err
		}
		out = next
		return nil
	})
	if err != nil {
		return alerts.Alert{}, err
	}
	return out, nil
}

// Clear implements alerts.Store.
func (s *Store) Clear(ctx context.Context, id string, value float64, at time.Time) (alerts.Alert, error) {
	if !finite(value) {
		return alerts.Alert{}, apperr.New(apperr.KindInvalid, "alert_invalid", "the value must be a finite number")
	}

	var out alerts.Alert
	err := postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		current, err := lockAlert(ctx, tx, id)
		if err != nil {
			return err
		}
		if !current.Open() {
			out = current
			return nil
		}

		next, err := scanAlert(tx.QueryRow(ctx, `
			UPDATE alerts
			SET cleared_at = GREATEST($2::timestamptz, raised_at),
			    updated_at = GREATEST($2::timestamptz, raised_at),
			    value = $3
			WHERE id = $1::text::uuid
			RETURNING `+columns,
			id, at.UTC().Truncate(time.Microsecond), value))
		if err != nil {
			return err
		}
		if err := insertEvent(ctx, tx, next, alerts.EventCleared, next.ClearedAt); err != nil {
			return err
		}
		out = next
		return nil
	})
	if err != nil {
		return alerts.Alert{}, err
	}
	return out, nil
}

// Acknowledge implements alerts.Store.
func (s *Store) Acknowledge(ctx context.Context, station stations.StationID, id, by string, at time.Time) (alerts.Alert, error) {
	if by == "" || len(by) > 255 {
		return alerts.Alert{}, apperr.New(apperr.KindInvalid, "alert_invalid", "the person acknowledging must be identified")
	}

	var out alerts.Alert
	err := postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		current, err := lockAlert(ctx, tx, id)
		if err != nil {
			return err
		}
		if current.Station != station {
			return alerts.NotFound()
		}
		if !current.AcknowledgedAt.IsZero() {
			out = current
			return nil
		}

		next, err := scanAlert(tx.QueryRow(ctx, `
			UPDATE alerts SET acknowledged_at = $2, acknowledged_by = $3
			WHERE id = $1::text::uuid
			RETURNING `+columns,
			id, at.UTC().Truncate(time.Microsecond), by))
		if err != nil {
			return err
		}
		if err := insertEvent(ctx, tx, next, alerts.EventAcknowledged, next.AcknowledgedAt); err != nil {
			return err
		}
		out = next
		return nil
	})
	if err != nil {
		return alerts.Alert{}, err
	}
	return out, nil
}

// List implements alerts.Store.
func (s *Store) List(ctx context.Context, station stations.StationID, activeOnly bool, limit int, before time.Time) ([]alerts.Alert, error) {
	if limit < 1 || limit > 1000 {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to 1000")
	}
	var beforeArg *time.Time
	if !before.IsZero() {
		b := before.UTC()
		beforeArg = &b
	}

	rows, err := s.pool.Query(ctx, `
		SELECT `+columns+`
		FROM alerts
		WHERE station_id = $1::text::uuid
		  AND (NOT $2::boolean OR cleared_at IS NULL)
		  AND ($3::timestamptz IS NULL OR raised_at < $3::timestamptz)
		ORDER BY raised_at DESC
		LIMIT $4`, station.String(), activeOnly, beforeArg, limit)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []alerts.Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}

func finite(f float64) bool { return f-f == 0 }
