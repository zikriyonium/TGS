// Package pgstore is the PostgreSQL implementation of commands.Store.
package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/commands"
	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/stations"
)

const columns = `row_id, id::text, device_id, station_id::text, seq, type, params::text, status, created_by,
	created_at, expires_at, sent_at, attempts, next_attempt_at, acked_at, detail`

// Store keeps commands in PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

var _ commands.Store = (*Store)(nil)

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

func scanCommand(row scanner) (commands.Command, error) {
	var c commands.Command
	var device, stationText, typ, paramsText, status string
	var seq int64
	var sent, acked *time.Time
	var detail *string

	err := row.Scan(&c.RowID, &c.ID, &device, &stationText, &seq, &typ, &paramsText, &status, &c.CreatedBy,
		&c.CreatedAt, &c.ExpiresAt, &sent, &c.Attempts, &c.NextAttempt, &acked, &detail)
	if errors.Is(err, pgx.ErrNoRows) {
		return commands.Command{}, commands.NotFound()
	}
	if err != nil {
		return commands.Command{}, postgres.MapError(err)
	}

	station, err := stations.ParseStationID(stationText)
	if err != nil {
		return commands.Command{}, apperr.Wrap(apperr.KindInternal, "station_id_corrupt", "stored station ID is not valid", err)
	}
	params := make(map[string]any)
	if err := json.Unmarshal([]byte(paramsText), &params); err != nil {
		return commands.Command{}, apperr.Wrap(apperr.KindInternal, "command_params_corrupt", "stored command parameters are not valid", err)
	}

	c.Device = devices.DeviceID(device)
	c.Station = station
	c.Seq = uint64(seq)
	c.Type = commands.Type(typ)
	c.Params = params
	c.Status = commands.Status(status)
	c.CreatedAt, c.ExpiresAt, c.NextAttempt = c.CreatedAt.UTC(), c.ExpiresAt.UTC(), c.NextAttempt.UTC()
	if sent != nil {
		c.SentAt = sent.UTC()
	}
	if acked != nil {
		c.AckedAt = acked.UTC()
	}
	if detail != nil {
		c.Detail = *detail
	}
	return c, nil
}

// Create implements commands.Store. The sequence number comes from a counter
// row of the device that is updated in the same transaction, so two commands
// never share a number and the numbers never go back.
func (s *Store) Create(ctx context.Context, n commands.NewCommand) (commands.Command, error) {
	if !n.Type.Valid() || n.By == "" || n.Device.Validate() != nil || n.Station.IsZero() || !n.Expires.After(n.At) {
		return commands.Command{}, apperr.New(apperr.KindInvalid, "command_invalid", "the command is not valid")
	}
	params, err := json.Marshal(n.Params)
	if err != nil {
		return commands.Command{}, apperr.Wrap(apperr.KindInvalid, "command_params_invalid", "the parameters cannot be stored", err)
	}

	var out commands.Command
	err = postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		var seq int64
		err := tx.QueryRow(ctx, `
			INSERT INTO device_command_counters (device_id, last_seq) VALUES ($1, 1)
			ON CONFLICT (device_id) DO UPDATE SET last_seq = device_command_counters.last_seq + 1
			RETURNING last_seq`, string(n.Device)).Scan(&seq)
		if err != nil {
			return err
		}

		if n.MaxOpen > 0 {
			var open int
			if err := tx.QueryRow(ctx,
				`SELECT count(*) FROM device_commands WHERE device_id = $1 AND status IN ('pending', 'sent')`,
				string(n.Device)).Scan(&open); err != nil {
				return err
			}
			if open >= n.MaxOpen {
				return commands.QueueFull()
			}
		}

		c, err := scanCommand(tx.QueryRow(ctx, `
			INSERT INTO device_commands (device_id, station_id, seq, type, params, created_by, created_at, expires_at, next_attempt_at)
			VALUES ($1, $2::text::uuid, $3, $4, $5::text::jsonb, $6, $7, $8, $7)
			RETURNING `+columns,
			string(n.Device), n.Station.String(), seq, string(n.Type), string(params), n.By, n.At.UTC(), n.Expires.UTC()))
		if err != nil {
			return err
		}
		out = c
		return nil
	})
	if err != nil {
		if postgres.SQLState(err) == "23503" {
			return commands.Command{}, apperr.Wrap(apperr.KindNotFound, "station_not_found", "station or device not found", err)
		}
		return commands.Command{}, err
	}
	return out, nil
}

// Get implements commands.Store.
func (s *Store) Get(ctx context.Context, station stations.StationID, id string) (commands.Command, error) {
	if !commands.ValidID(id) {
		return commands.Command{}, commands.NotFound()
	}
	return scanCommand(s.pool.QueryRow(ctx,
		`SELECT `+columns+` FROM device_commands WHERE id = $1::text::uuid AND station_id = $2::text::uuid`,
		id, station.String()))
}

// List implements commands.Store.
func (s *Store) List(ctx context.Context, station stations.StationID, beforeRowID int64, limit int) ([]commands.Command, error) {
	if limit < 1 || limit > 500 {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to 500")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+columns+`
		FROM device_commands
		WHERE station_id = $1::text::uuid AND ($2::bigint = 0 OR row_id < $2::bigint)
		ORDER BY row_id DESC
		LIMIT $3`, station.String(), beforeRowID, limit)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()
	return collect(rows)
}

func collect(rows pgx.Rows) ([]commands.Command, error) {
	var out []commands.Command
	for rows.Next() {
		c, err := scanCommand(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}

// Cancel implements commands.Store.
func (s *Store) Cancel(ctx context.Context, station stations.StationID, id, _ string, _ time.Time) (commands.Command, error) {
	if !commands.ValidID(id) {
		return commands.Command{}, commands.NotFound()
	}
	c, err := scanCommand(s.pool.QueryRow(ctx, `
		UPDATE device_commands SET status = 'cancelled'
		WHERE id = $1::text::uuid AND station_id = $2::text::uuid AND status IN ('pending', 'sent')
		RETURNING `+columns, id, station.String()))
	if err == nil {
		return c, nil
	}
	if apperr.CodeOf(err) != "command_not_found" {
		return commands.Command{}, err
	}

	// Either it is already over or it does not exist.
	existing, err := s.Get(ctx, station, id)
	if err != nil {
		return commands.Command{}, err
	}
	if existing.Status == commands.StatusCancelled {
		return existing, nil
	}
	return commands.Command{}, commands.NotCancellable()
}

// Due implements commands.Store.
func (s *Store) Due(ctx context.Context, now time.Time, limit int) ([]commands.Command, error) {
	if limit < 1 || limit > 1000 {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to 1000")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+columns+`
		FROM device_commands
		WHERE status IN ('pending', 'sent') AND next_attempt_at <= $1 AND expires_at > $1
		ORDER BY next_attempt_at, row_id
		LIMIT $2`, now, limit)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()
	return collect(rows)
}

// MarkSent implements commands.Store.
func (s *Store) MarkSent(ctx context.Context, id string, at, nextAttempt time.Time) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE device_commands
		SET status = 'sent', sent_at = $2, attempts = attempts + 1, next_attempt_at = $3
		WHERE id = $1::text::uuid AND status IN ('pending', 'sent')`, id, at.UTC(), nextAttempt.UTC())
	if err != nil {
		return postgres.MapError(err)
	}
	return nil
}

// MarkFailed implements commands.Store.
func (s *Store) MarkFailed(ctx context.Context, id string, _ time.Time, detail string) error {
	if len(detail) > 200 {
		detail = detail[:200]
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE device_commands SET status = 'failed', detail = $2
		WHERE id = $1::text::uuid AND status IN ('pending', 'sent')`, id, detail)
	if err != nil {
		return postgres.MapError(err)
	}
	return nil
}

// ExpireDue implements commands.Store.
func (s *Store) ExpireDue(ctx context.Context, now time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `
		UPDATE device_commands SET status = 'expired'
		WHERE status IN ('pending', 'sent') AND expires_at <= $1`, now)
	if err != nil {
		return 0, postgres.MapError(err)
	}
	return int(tag.RowsAffected()), nil
}

// Ack implements commands.Store.
func (s *Store) Ack(ctx context.Context, device devices.DeviceID, ack commands.Ack, at time.Time) (commands.Command, bool, error) {
	var out commands.Command
	applied := false
	err := postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		c, err := scanCommand(tx.QueryRow(ctx,
			`SELECT `+columns+` FROM device_commands WHERE id = $1::text::uuid FOR UPDATE`, ack.ID))
		if err != nil {
			return err
		}
		if c.Device != device {
			return commands.NotFound()
		}
		if !c.Status.Open() {
			out = c
			return nil
		}

		status := commands.StatusFailed
		switch ack.Status {
		case commands.AckOK:
			status = commands.StatusAcked
		case commands.AckRejected:
			status = commands.StatusRejected
		}
		next, err := scanCommand(tx.QueryRow(ctx, `
			UPDATE device_commands SET status = $2, acked_at = $3, detail = $4
			WHERE id = $1::text::uuid
			RETURNING `+columns, ack.ID, string(status), at.UTC(), ack.Detail))
		if err != nil {
			return err
		}
		out, applied = next, true
		return nil
	})
	if err != nil {
		return commands.Command{}, false, err
	}
	return out, applied, nil
}

// PurgeFinishedBefore implements commands.Store.
func (s *Store) PurgeFinishedBefore(ctx context.Context, before time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM device_commands WHERE status NOT IN ('pending', 'sent') AND created_at < $1`, before)
	if err != nil {
		return 0, postgres.MapError(err)
	}
	return int(tag.RowsAffected()), nil
}
