// Package pgstore implements stations.Repository on PostgreSQL.
//
// Differences from stations.MemoryRepository: a device must already exist in
// the devices table (registered at provisioning), otherwise binding it fails
// with device_not_registered, and the overlap rules are enforced by the
// database itself.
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
	"github.com/zikriyonium/TGS/internal/stations"
)

const stationColumns = `id::text, code, name, village, district, state, created_at, closed_at`

// Store is a PostgreSQL-backed stations.Repository.
type Store struct {
	pool *pgxpool.Pool
}

var _ stations.Repository = (*Store)(nil)

// New creates a Store on pool.
func New(pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	return &Store{pool: pool}, nil
}

// Create stores a new station.
func (s *Store) Create(ctx context.Context, st stations.Station) error {
	if err := st.Validate(); err != nil {
		return err
	}
	var closed *time.Time
	if !st.ClosedAt.IsZero() {
		c := st.ClosedAt
		closed = &c
	}

	_, err := s.pool.Exec(ctx, `
		INSERT INTO stations (id, code, name, village, district, state, created_at, closed_at)
		VALUES ($1::text::uuid, $2, $3, $4, $5, $6, $7, $8)`,
		st.ID.String(), string(st.Code), st.Name, st.Village, st.District, st.State, st.CreatedAt, closed)
	if err != nil {
		return mapCreateError(err)
	}
	return nil
}

// GetByID returns the station with the given ID.
func (s *Store) GetByID(ctx context.Context, id stations.StationID) (stations.Station, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+stationColumns+` FROM stations WHERE id = $1::text::uuid`, id.String())
	return scanStation(row)
}

// GetByCode returns the station with the given code.
func (s *Store) GetByCode(ctx context.Context, code stations.StationCode) (stations.Station, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+stationColumns+` FROM stations WHERE code = $1`, string(code))
	return scanStation(row)
}

// Close closes a station and its open binding.
func (s *Store) Close(ctx context.Context, id stations.StationID, at time.Time) error {
	return postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		locked, err := lockStation(ctx, tx, id)
		if err != nil {
			return err
		}
		if locked.closed {
			return apperr.New(apperr.KindConflict, "station_already_closed", "station is already closed")
		}
		if !at.After(locked.createdAt) {
			return apperr.New(apperr.KindInvalid, "station_close_time_invalid", "close time must be after the station was created")
		}

		var tooEarly int64
		err = tx.QueryRow(ctx, `
			SELECT count(*) FROM station_device_bindings
			WHERE station_id = $1::text::uuid AND valid_to IS NULL AND valid_from >= $2`,
			id.String(), at).Scan(&tooEarly)
		if err != nil {
			return err
		}
		if tooEarly > 0 {
			return apperr.New(apperr.KindInvalid, "binding_close_time_invalid", "close time must be after the binding started")
		}

		if _, err := tx.Exec(ctx, `
			UPDATE station_device_bindings SET valid_to = $2
			WHERE station_id = $1::text::uuid AND valid_to IS NULL`, id.String(), at); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE stations SET closed_at = $2 WHERE id = $1::text::uuid`, id.String(), at)
		return err
	})
}

// BindDevice adds a binding.
func (s *Store) BindDevice(ctx context.Context, b stations.Binding) error {
	if err := b.Validate(); err != nil {
		return err
	}
	return postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		locked, err := lockStation(ctx, tx, b.StationID)
		if err != nil {
			return err
		}
		if locked.closed {
			return apperr.New(apperr.KindConflict, "station_closed", "station is closed")
		}
		if b.From.Before(locked.createdAt) {
			return apperr.New(apperr.KindInvalid, "binding_before_station", "a binding cannot start before its station was created")
		}
		return insertBinding(ctx, tx, b)
	})
}

// ReplaceDevice swaps the device installed at a station.
func (s *Store) ReplaceDevice(ctx context.Context, id stations.StationID, device devices.DeviceID, at time.Time) error {
	if err := device.Validate(); err != nil {
		return err
	}
	return postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		locked, err := lockStation(ctx, tx, id)
		if err != nil {
			return err
		}
		if locked.closed {
			return apperr.New(apperr.KindConflict, "station_closed", "station is closed")
		}

		var sameDevice int64
		err = tx.QueryRow(ctx, `
			SELECT count(*) FROM station_device_bindings
			WHERE station_id = $1::text::uuid AND valid_to IS NULL AND device_id = $2`,
			id.String(), string(device)).Scan(&sameDevice)
		if err != nil {
			return err
		}
		if sameDevice > 0 {
			return apperr.New(apperr.KindConflict, "device_already_bound", "this device is already bound to the station")
		}

		var openFrom time.Time
		err = tx.QueryRow(ctx, `
			SELECT valid_from FROM station_device_bindings
			WHERE station_id = $1::text::uuid AND valid_to IS NULL
			FOR UPDATE`, id.String()).Scan(&openFrom)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(apperr.KindNotFound, "binding_not_found", "the station has no active device to replace")
		}
		if err != nil {
			return err
		}
		if !at.After(openFrom) {
			return apperr.New(apperr.KindInvalid, "binding_close_time_invalid", "close time must be after the binding started")
		}

		if _, err := tx.Exec(ctx, `
			UPDATE station_device_bindings SET valid_to = $2
			WHERE station_id = $1::text::uuid AND valid_to IS NULL`, id.String(), at); err != nil {
			return err
		}
		return insertBinding(ctx, tx, stations.Binding{StationID: id, DeviceID: device, From: at})
	})
}

// Bindings returns the station's bindings ordered by start time.
func (s *Store) Bindings(ctx context.Context, id stations.StationID) ([]stations.Binding, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM stations WHERE id = $1::text::uuid)`, id.String()).Scan(&exists)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	if !exists {
		return nil, errNotFound()
	}

	rows, err := s.pool.Query(ctx, `
		SELECT station_id::text, device_id, valid_from, valid_to
		FROM station_device_bindings
		WHERE station_id = $1::text::uuid
		ORDER BY valid_from`, id.String())
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	out := make([]stations.Binding, 0)
	for rows.Next() {
		var stationText, device string
		var from time.Time
		var to *time.Time
		if err := rows.Scan(&stationText, &device, &from, &to); err != nil {
			return nil, postgres.MapError(err)
		}
		stationID, err := stations.ParseStationID(stationText)
		if err != nil {
			return nil, apperr.Wrap(apperr.KindInternal, "station_id_corrupt", "stored station ID is not valid", err)
		}
		b := stations.Binding{StationID: stationID, DeviceID: devices.DeviceID(device), From: from.UTC()}
		if to != nil {
			b.To = to.UTC()
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}

// StationForDevice returns the station the device served at time when.
func (s *Store) StationForDevice(ctx context.Context, device devices.DeviceID, when time.Time) (stations.StationID, error) {
	var stationText string
	err := s.pool.QueryRow(ctx, `
		SELECT station_id::text FROM station_device_bindings
		WHERE device_id = $1 AND valid_from <= $2 AND (valid_to IS NULL OR $2 < valid_to)`,
		string(device), when).Scan(&stationText)
	if errors.Is(err, pgx.ErrNoRows) {
		return stations.StationID{}, apperr.New(apperr.KindNotFound, "binding_not_found", "no station is bound to this device at that time")
	}
	if err != nil {
		return stations.StationID{}, postgres.MapError(err)
	}
	id, err := stations.ParseStationID(stationText)
	if err != nil {
		return stations.StationID{}, apperr.Wrap(apperr.KindInternal, "station_id_corrupt", "stored station ID is not valid", err)
	}
	return id, nil
}

type lockedStation struct {
	createdAt time.Time
	closed    bool
}

// lockStation locks the station row for the rest of the transaction, which
// serialises changes to one station's bindings.
func lockStation(ctx context.Context, tx pgx.Tx, id stations.StationID) (lockedStation, error) {
	var created time.Time
	var closed *time.Time
	err := tx.QueryRow(ctx, `
		SELECT created_at, closed_at FROM stations
		WHERE id = $1::text::uuid FOR UPDATE`, id.String()).Scan(&created, &closed)
	if errors.Is(err, pgx.ErrNoRows) {
		return lockedStation{}, errNotFound()
	}
	if err != nil {
		return lockedStation{}, err
	}
	return lockedStation{createdAt: created.UTC(), closed: closed != nil}, nil
}

func insertBinding(ctx context.Context, tx pgx.Tx, b stations.Binding) error {
	var to *time.Time
	if !b.To.IsZero() {
		t := b.To
		to = &t
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO station_device_bindings (station_id, device_id, valid_from, valid_to)
		VALUES ($1::text::uuid, $2, $3, $4)`,
		b.StationID.String(), string(b.DeviceID), b.From, to)
	if err != nil {
		return mapBindingError(err)
	}
	return nil
}

func scanStation(row pgx.Row) (stations.Station, error) {
	var idText, code, name, village, district, state string
	var created time.Time
	var closed *time.Time

	err := row.Scan(&idText, &code, &name, &village, &district, &state, &created, &closed)
	if errors.Is(err, pgx.ErrNoRows) {
		return stations.Station{}, errNotFound()
	}
	if err != nil {
		return stations.Station{}, postgres.MapError(err)
	}

	id, err := stations.ParseStationID(idText)
	if err != nil {
		return stations.Station{}, apperr.Wrap(apperr.KindInternal, "station_id_corrupt", "stored station ID is not valid", err)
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
	return st, nil
}

func mapCreateError(err error) error {
	switch postgres.Constraint(err) {
	case "stations_pkey":
		return apperr.Wrap(apperr.KindConflict, "station_exists", "station already exists", err)
	case "stations_code_unique":
		return apperr.Wrap(apperr.KindConflict, "station_code_taken", "station code is already in use", err)
	case "stations_open_name_unique":
		return apperr.Wrap(apperr.KindConflict, "station_name_taken", "another open station in this district already has this name", err)
	}
	return postgres.MapError(err)
}

func mapBindingError(err error) error {
	switch postgres.Constraint(err) {
	case "bindings_station_no_overlap":
		return apperr.Wrap(apperr.KindConflict, "binding_overlap_station", "a station cannot have two devices at the same time", err)
	case "bindings_device_no_overlap":
		return apperr.Wrap(apperr.KindConflict, "binding_overlap_device", "a device cannot serve two stations at the same time", err)
	}
	if postgres.SQLState(err) == "23503" {
		return apperr.Wrap(apperr.KindNotFound, "device_not_registered", "the device is not registered", err)
	}
	return postgres.MapError(err)
}

func errNotFound() error {
	return apperr.New(apperr.KindNotFound, "station_not_found", "station not found")
}
