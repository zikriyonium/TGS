// Package pgdirectory is the PostgreSQL device registry used by ingestion.
package pgdirectory

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/ingestion"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

// Directory looks devices up in the devices table.
type Directory struct {
	pool *pgxpool.Pool
}

var _ ingestion.Directory = (*Directory)(nil)

// New creates a Directory on pool.
func New(pool *pgxpool.Pool) (*Directory, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	return &Directory{pool: pool}, nil
}

// Lookup returns the registration of a device, or a KindNotFound error with
// code device_not_registered.
func (d *Directory) Lookup(ctx context.Context, id devices.DeviceID) (ingestion.DeviceInfo, error) {
	var simulated, revoked bool
	err := d.pool.QueryRow(ctx,
		`SELECT simulated, revoked_at IS NOT NULL FROM devices WHERE device_id = $1`,
		string(id)).Scan(&simulated, &revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return ingestion.DeviceInfo{}, apperr.New(apperr.KindNotFound, "device_not_registered", "the device is not registered")
	}
	if err != nil {
		return ingestion.DeviceInfo{}, postgres.MapError(err)
	}
	return ingestion.DeviceInfo{Simulated: simulated, Revoked: revoked}, nil
}

// Register adds a device to the registry. A device that is already
// registered is left unchanged.
func Register(ctx context.Context, pool *pgxpool.Pool, id devices.DeviceID, simulated bool) error {
	if err := id.Validate(); err != nil {
		return err
	}
	_, err := pool.Exec(ctx,
		`INSERT INTO devices (device_id, simulated) VALUES ($1, $2) ON CONFLICT (device_id) DO NOTHING`,
		string(id), simulated)
	if err != nil {
		return postgres.MapError(err)
	}
	return nil
}
