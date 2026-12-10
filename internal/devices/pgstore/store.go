// Package pgstore is the PostgreSQL implementation of devices.Registry.
package pgstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

const columns = `device_id, simulated, created_at, revoked_at`

// Store keeps the device registry in the devices table.
type Store struct {
	pool *pgxpool.Pool
}

var _ devices.Registry = (*Store)(nil)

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

func scanDevice(row scanner) (devices.Device, error) {
	var id string
	var simulated bool
	var created time.Time
	var revoked *time.Time

	err := row.Scan(&id, &simulated, &created, &revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return devices.Device{}, devices.DeviceNotFound()
	}
	if err != nil {
		return devices.Device{}, postgres.MapError(err)
	}

	d := devices.Device{ID: devices.DeviceID(id), Simulated: simulated, CreatedAt: created.UTC()}
	if revoked != nil {
		d.RevokedAt = revoked.UTC()
	}
	return d, nil
}

// Register implements devices.Registry.
func (s *Store) Register(ctx context.Context, id devices.DeviceID, simulated bool, at time.Time) (devices.Device, error) {
	if err := id.Validate(); err != nil {
		return devices.Device{}, err
	}
	if at.IsZero() {
		return devices.Device{}, apperr.New(apperr.KindInvalid, "device_time_invalid", "the registration time is required")
	}

	row := s.pool.QueryRow(ctx, `
		INSERT INTO devices (device_id, simulated, created_at)
		VALUES ($1, $2, $3)
		RETURNING `+columns, string(id), simulated, at)
	d, err := scanDevice(row)
	if err != nil {
		if postgres.SQLState(err) == "23505" {
			return devices.Device{}, apperr.Wrap(apperr.KindConflict, "device_exists", "this device is already registered", err)
		}
		return devices.Device{}, err
	}
	return d, nil
}

// Get implements devices.Registry.
func (s *Store) Get(ctx context.Context, id devices.DeviceID) (devices.Device, error) {
	if err := id.Validate(); err != nil {
		return devices.Device{}, err
	}
	return scanDevice(s.pool.QueryRow(ctx, `SELECT `+columns+` FROM devices WHERE device_id = $1`, string(id)))
}

// Revoke implements devices.Registry.
func (s *Store) Revoke(ctx context.Context, id devices.DeviceID, at time.Time) (devices.Device, error) {
	if err := id.Validate(); err != nil {
		return devices.Device{}, err
	}

	row := s.pool.QueryRow(ctx, `
		UPDATE devices SET revoked_at = GREATEST($2::timestamptz, created_at)
		WHERE device_id = $1 AND revoked_at IS NULL
		RETURNING `+columns, string(id), at)
	d, err := scanDevice(row)
	if err == nil {
		return d, nil
	}
	if apperr.CodeOf(err) != "device_not_found" {
		return devices.Device{}, err
	}
	// Either the device is already revoked (return it as it is) or it does
	// not exist (Get says so).
	return s.Get(ctx, id)
}

// List implements devices.Registry.
func (s *Store) List(ctx context.Context, afterID devices.DeviceID, limit int) ([]devices.Device, error) {
	if limit < 1 || limit > 1000 {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to 1000")
	}

	rows, err := s.pool.Query(ctx, `
		SELECT `+columns+`
		FROM devices
		WHERE device_id > $1
		ORDER BY device_id
		LIMIT $2`, string(afterID), limit)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []devices.Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}
