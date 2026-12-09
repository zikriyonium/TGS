// Package pgstore is the PostgreSQL implementation of signup.Store.
package pgstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/signup"
	"github.com/zikriyonium/TGS/internal/stations"
)

const requestColumns = `id::text, invite_id::text, subject, station_id::text, status, created_at, decided_at, decided_by`

// Store keeps invites and requests in PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

var _ signup.Store = (*Store)(nil)

// New creates a Store on pool.
func New(pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	return &Store{pool: pool}, nil
}

// CreateInvite implements signup.Store.
func (s *Store) CreateInvite(ctx context.Context, n signup.NewInvite) (signup.Invite, error) {
	var id string
	err := s.pool.QueryRow(ctx, `
		INSERT INTO signup_invites (code_sha256, station_id, created_by, created_at, expires_at)
		VALUES ($1, $2::text::uuid, $3, $4, $5)
		RETURNING id::text`,
		n.CodeHash, n.Station.String(), n.CreatedBy, n.CreatedAt, n.ExpiresAt).Scan(&id)
	if err != nil {
		switch {
		case postgres.SQLState(err) == "23503":
			return signup.Invite{}, apperr.Wrap(apperr.KindNotFound, "station_not_found", "station not found", err)
		case postgres.SQLState(err) == "23505":
			return signup.Invite{}, apperr.Wrap(apperr.KindConflict, "invite_exists", "an invite with this code already exists", err)
		}
		return signup.Invite{}, postgres.MapError(err)
	}
	return signup.Invite{ID: id, Station: n.Station, CreatedBy: n.CreatedBy, CreatedAt: n.CreatedAt.UTC(), ExpiresAt: n.ExpiresAt.UTC()}, nil
}

// ClaimInvite implements signup.Store. The update is one atomic statement, so
// two people redeeming the same code at once cannot both succeed.
func (s *Store) ClaimInvite(ctx context.Context, codeHash []byte, now time.Time) (signup.Invite, error) {
	var id, stationText, createdBy string
	var created, expires time.Time
	err := s.pool.QueryRow(ctx, `
		UPDATE signup_invites SET redeemed_at = $2
		WHERE code_sha256 = $1 AND redeemed_at IS NULL AND revoked_at IS NULL AND expires_at > $2
		RETURNING id::text, station_id::text, created_by, created_at, expires_at`,
		codeHash, now).Scan(&id, &stationText, &createdBy, &created, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return signup.Invite{}, signup.InviteInvalid()
	}
	if err != nil {
		return signup.Invite{}, postgres.MapError(err)
	}
	station, err := stations.ParseStationID(stationText)
	if err != nil {
		return signup.Invite{}, apperr.Wrap(apperr.KindInternal, "station_id_corrupt", "stored station ID is not valid", err)
	}
	return signup.Invite{ID: id, Station: station, CreatedBy: createdBy, CreatedAt: created.UTC(), ExpiresAt: expires.UTC(), RedeemedAt: now.UTC()}, nil
}

// ReleaseInvite implements signup.Store.
func (s *Store) ReleaseInvite(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE signup_invites SET redeemed_at = NULL
		WHERE id = $1::text::uuid
		  AND NOT EXISTS (SELECT 1 FROM signup_requests WHERE invite_id = $1::text::uuid)`, id)
	if err != nil {
		return postgres.MapError(err)
	}
	return nil
}

// CreateRequest implements signup.Store.
func (s *Store) CreateRequest(ctx context.Context, n signup.NewRequest) (signup.Request, error) {
	row := s.pool.QueryRow(ctx, `
		INSERT INTO signup_requests (invite_id, subject, station_id, created_at)
		VALUES ($1::text::uuid, $2, $3::text::uuid, $4)
		RETURNING `+requestColumns,
		n.InviteID, n.Subject, n.Station.String(), n.CreatedAt)
	req, err := scanRequest(row)
	if err != nil {
		if postgres.SQLState(err) == "23505" {
			return signup.Request{}, apperr.Wrap(apperr.KindConflict, "request_exists", "a sign-up request already exists for this invite or user", err)
		}
		return signup.Request{}, err
	}
	return req, nil
}

// ListPending implements signup.Store.
func (s *Store) ListPending(ctx context.Context, limit int) ([]signup.Request, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT `+requestColumns+`
		FROM signup_requests
		WHERE status = 'pending'
		ORDER BY created_at, id
		LIMIT $1`, limit)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []signup.Request
	for rows.Next() {
		req, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, req)
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}

// Approve implements signup.Store. The decision and the role assignment are
// written in one transaction.
func (s *Store) Approve(ctx context.Context, id, by string, now time.Time) (signup.Request, error) {
	var out signup.Request
	err := postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		req, err := lockRequest(ctx, tx, id)
		if err != nil {
			return err
		}
		switch req.Status {
		case signup.StatusApproved:
			out = req
			return nil
		case signup.StatusRejected:
			return apperr.New(apperr.KindConflict, "request_already_rejected", "this sign-up request was already rejected")
		}

		if _, err := tx.Exec(ctx, `
			UPDATE signup_requests SET status = 'approved', decided_at = $2, decided_by = $3
			WHERE id = $1::text::uuid`, id, now, by); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO role_assignments (subject, role, station_id, created_by)
			SELECT $1::text, 'station_admin', $2::text::uuid, $3::text
			WHERE NOT EXISTS (
				SELECT 1 FROM role_assignments
				WHERE subject = $1::text AND role = 'station_admin' AND station_id = $2::text::uuid AND revoked_at IS NULL
			)`, req.Subject, req.Station.String(), by); err != nil {
			return err
		}

		req.Status, req.DecidedAt, req.DecidedBy = signup.StatusApproved, now.UTC(), by
		out = req
		return nil
	})
	if err != nil {
		return signup.Request{}, err
	}
	return out, nil
}

// Reject implements signup.Store.
func (s *Store) Reject(ctx context.Context, id, by string, now time.Time) (signup.Request, error) {
	var out signup.Request
	err := postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		req, err := lockRequest(ctx, tx, id)
		if err != nil {
			return err
		}
		switch req.Status {
		case signup.StatusRejected:
			out = req
			return nil
		case signup.StatusApproved:
			return apperr.New(apperr.KindConflict, "request_already_approved", "this sign-up request was already approved")
		}

		if _, err := tx.Exec(ctx, `
			UPDATE signup_requests SET status = 'rejected', decided_at = $2, decided_by = $3
			WHERE id = $1::text::uuid`, id, now, by); err != nil {
			return err
		}
		req.Status, req.DecidedAt, req.DecidedBy = signup.StatusRejected, now.UTC(), by
		out = req
		return nil
	})
	if err != nil {
		return signup.Request{}, err
	}
	return out, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanRequest(row scanner) (signup.Request, error) {
	var id, inviteID, subject, stationText, status string
	var created time.Time
	var decidedAt *time.Time
	var decidedBy *string

	err := row.Scan(&id, &inviteID, &subject, &stationText, &status, &created, &decidedAt, &decidedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return signup.Request{}, signup.RequestNotFound()
	}
	if err != nil {
		return signup.Request{}, postgres.MapError(err)
	}
	station, err := stations.ParseStationID(stationText)
	if err != nil {
		return signup.Request{}, apperr.Wrap(apperr.KindInternal, "station_id_corrupt", "stored station ID is not valid", err)
	}

	req := signup.Request{ID: id, InviteID: inviteID, Subject: subject, Station: station, Status: status, CreatedAt: created.UTC()}
	if decidedAt != nil {
		req.DecidedAt = decidedAt.UTC()
	}
	if decidedBy != nil {
		req.DecidedBy = *decidedBy
	}
	return req, nil
}

func lockRequest(ctx context.Context, tx pgx.Tx, id string) (signup.Request, error) {
	return scanRequest(tx.QueryRow(ctx, `SELECT `+requestColumns+` FROM signup_requests WHERE id = $1::text::uuid FOR UPDATE`, id))
}
