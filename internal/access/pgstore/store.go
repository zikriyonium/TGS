// Package pgstore is the PostgreSQL implementation of access.Store. Farmer
// access is a row of role_assignments with the role farmer.
package pgstore

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/access"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/stations"
)

// Store keeps farmer access in PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

var _ access.Store = (*Store)(nil)

// New creates a Store on pool.
func New(pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	return &Store{pool: pool}, nil
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func notFound() error {
	return apperr.New(apperr.KindNotFound, "farmer_access_not_found", "farmer access not found")
}

func activeFarmer(ctx context.Context, q querier, station stations.StationID, subject string) (access.Access, bool, error) {
	var id int64
	var granted time.Time
	err := q.QueryRow(ctx, `
		SELECT id, created_at FROM role_assignments
		WHERE subject = $1 AND role = 'farmer' AND station_id = $2::text::uuid AND revoked_at IS NULL`,
		subject, station.String()).Scan(&id, &granted)
	if errors.Is(err, pgx.ErrNoRows) {
		return access.Access{}, false, nil
	}
	if err != nil {
		return access.Access{}, false, err
	}
	return access.Access{ID: strconv.FormatInt(id, 10), Subject: subject, Station: station, GrantedAt: granted.UTC()}, true, nil
}

// Grant implements access.Store.
func (s *Store) Grant(ctx context.Context, station stations.StationID, subject, by string, at time.Time) (access.Access, bool, error) {
	var out access.Access
	created := false

	err := postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		existing, found, err := activeFarmer(ctx, tx, station, subject)
		if err != nil {
			return err
		}
		if found {
			out = existing
			return nil
		}

		var id int64
		var granted time.Time
		err = tx.QueryRow(ctx, `
			INSERT INTO role_assignments (subject, role, station_id, created_at, created_by)
			VALUES ($1, 'farmer', $2::text::uuid, $3, $4)
			RETURNING id, created_at`, subject, station.String(), at, by).Scan(&id, &granted)
		if err != nil {
			return err
		}
		out = access.Access{ID: strconv.FormatInt(id, 10), Subject: subject, Station: station, GrantedAt: granted.UTC()}
		created = true
		return nil
	})
	if err == nil {
		return out, created, nil
	}

	switch {
	case postgres.SQLState(err) == "23503":
		return access.Access{}, false, apperr.Wrap(apperr.KindNotFound, "station_not_found", "station not found", err)
	case postgres.Constraint(err) == "role_assignments_active_unique":
		// Somebody granted the same access at the same moment: use theirs.
		existing, found, readErr := activeFarmer(ctx, s.pool, station, subject)
		if readErr != nil {
			return access.Access{}, false, postgres.MapError(readErr)
		}
		if found {
			return existing, false, nil
		}
	}
	return access.Access{}, false, err
}

// Revoke implements access.Store.
func (s *Store) Revoke(ctx context.Context, station stations.StationID, id, by string, at time.Time) error {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n < 1 {
		return notFound()
	}

	tag, err := s.pool.Exec(ctx, `
		UPDATE role_assignments SET revoked_at = $3, revoked_by = $4
		WHERE id = $1 AND station_id = $2::text::uuid AND role = 'farmer' AND revoked_at IS NULL`,
		n, station.String(), at, by)
	if err != nil {
		return postgres.MapError(err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}

	// Either it was revoked already (nothing to do) or it is not one of this
	// station's farmers.
	var exists bool
	err = s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM role_assignments WHERE id = $1 AND station_id = $2::text::uuid AND role = 'farmer')`,
		n, station.String()).Scan(&exists)
	if err != nil {
		return postgres.MapError(err)
	}
	if !exists {
		return notFound()
	}
	return nil
}

// List implements access.Store.
func (s *Store) List(ctx context.Context, station stations.StationID, afterID string, limit int) ([]access.Access, error) {
	if limit < 1 || limit > access.MaxListLimit {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to "+strconv.Itoa(access.MaxListLimit))
	}
	var after int64
	if afterID != "" {
		n, err := strconv.ParseInt(afterID, 10, 64)
		if err != nil || n < 0 {
			return nil, apperr.New(apperr.KindInvalid, "cursor_invalid", "the cursor is not valid")
		}
		after = n
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, subject, created_at
		FROM role_assignments
		WHERE station_id = $1::text::uuid AND role = 'farmer' AND revoked_at IS NULL AND id > $2
		ORDER BY id
		LIMIT $3`, station.String(), after, limit)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []access.Access
	for rows.Next() {
		var id int64
		var subject string
		var granted time.Time
		if err := rows.Scan(&id, &subject, &granted); err != nil {
			return nil, postgres.MapError(err)
		}
		out = append(out, access.Access{ID: strconv.FormatInt(id, 10), Subject: subject, Station: station, GrantedAt: granted.UTC()})
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}
