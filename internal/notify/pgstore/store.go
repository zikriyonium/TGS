// Package pgstore is the PostgreSQL implementation of notify.Store.
package pgstore

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/notify"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// Store keeps notifications in PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

var _ notify.Store = (*Store)(nil)

// New creates a Store on pool.
func New(pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	return &Store{pool: pool}, nil
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit]
}

type event struct {
	id      int64
	kind    string
	at      time.Time
	station string
}

// FanOut implements notify.Store. The events are locked while they are
// processed, so two workers never create the same notifications.
func (s *Store) FanOut(ctx context.Context, now time.Time, maxAge time.Duration, limit int) (notify.FanOutResult, error) {
	if limit < 1 || limit > 1000 {
		return notify.FanOutResult{}, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to 1000")
	}

	var res notify.FanOutResult
	err := postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		res = notify.FanOutResult{}

		rows, err := tx.Query(ctx, `
			SELECT e.id, e.kind, e.occurred_at, a.station_id::text
			FROM alert_events e
			JOIN alerts a ON a.id = e.alert_id
			WHERE e.fanned_out_at IS NULL AND NOT e.simulated
			ORDER BY e.id
			LIMIT $1
			FOR UPDATE OF e SKIP LOCKED`, limit)
		if err != nil {
			return err
		}
		var events []event
		for rows.Next() {
			var e event
			if err := rows.Scan(&e.id, &e.kind, &e.at, &e.station); err != nil {
				rows.Close()
				return err
			}
			events = append(events, e)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		for _, e := range events {
			res.Events++
			switch {
			case now.Sub(e.at) > maxAge:
				res.Expired++
			case notify.Notifies(e.kind):
				tag, err := tx.Exec(ctx, `
					INSERT INTO notifications (event_id, push_token_id, next_attempt_at, created_at)
					SELECT $1, t.id, $2, $2
					FROM push_tokens t
					WHERE t.subject IN (
						SELECT ra.subject FROM role_assignments ra
						WHERE ra.station_id = $3::text::uuid
						  AND ra.role IN ('farmer', 'station_admin')
						  AND ra.revoked_at IS NULL
					)
					ON CONFLICT (event_id, push_token_id) DO NOTHING`, e.id, now, e.station)
				if err != nil {
					return err
				}
				res.Queued += int(tag.RowsAffected())
			}

			if _, err := tx.Exec(ctx, `UPDATE alert_events SET fanned_out_at = $2 WHERE id = $1`, e.id, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return notify.FanOutResult{}, err
	}
	return res, nil
}

// Due implements notify.Store.
func (s *Store) Due(ctx context.Context, now time.Time, limit int) ([]notify.Pending, error) {
	if limit < 1 || limit > 1000 {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to 1000")
	}

	rows, err := s.pool.Query(ctx, `
		SELECT n.id, t.id::text, t.token, n.attempts, e.kind, e.occurred_at, a.id::text, a.station_id::text,
		       s.name, a.metric, a.direction, e.severity, e.value
		FROM notifications n
		JOIN alert_events e ON e.id = n.event_id
		JOIN alerts a ON a.id = e.alert_id
		JOIN stations s ON s.id = a.station_id
		JOIN push_tokens t ON t.id = n.push_token_id
		WHERE n.status = 'pending' AND n.next_attempt_at <= $1
		ORDER BY n.next_attempt_at, n.id
		LIMIT $2`, now, limit)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []notify.Pending
	for rows.Next() {
		var p notify.Pending
		var metric, direction, severity string
		err := rows.Scan(&p.ID, &p.TokenID, &p.Token, &p.Attempts, &p.EventKind, &p.EventAt, &p.AlertID, &p.StationID,
			&p.StationName, &metric, &direction, &severity, &p.Value)
		if err != nil {
			return nil, postgres.MapError(err)
		}
		p.EventAt = p.EventAt.UTC()
		p.Metric = telemetry.Metric(metric)
		p.Direction = alerts.Direction(direction)
		p.Severity = alerts.Severity(severity)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}

// MarkSent implements notify.Store.
func (s *Store) MarkSent(ctx context.Context, id int64, at time.Time) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE notifications
		SET status = 'sent', attempts = attempts + 1, finished_at = $2, last_error = NULL
		WHERE id = $1 AND status = 'pending'`, id, at)
	if err != nil {
		return postgres.MapError(err)
	}
	return nil
}

// MarkRetry implements notify.Store.
func (s *Store) MarkRetry(ctx context.Context, id int64, nextAttempt time.Time, reason string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE notifications
		SET attempts = attempts + 1, next_attempt_at = $2, last_error = $3
		WHERE id = $1 AND status = 'pending'`, id, nextAttempt, truncate(reason, 200))
	if err != nil {
		return postgres.MapError(err)
	}
	return nil
}

// MarkFailed implements notify.Store.
func (s *Store) MarkFailed(ctx context.Context, id int64, at time.Time, reason string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE notifications
		SET status = 'failed', attempts = attempts + 1, finished_at = $2, last_error = $3
		WHERE id = $1 AND status = 'pending'`, id, at, truncate(reason, 200))
	if err != nil {
		return postgres.MapError(err)
	}
	return nil
}

// DeleteToken implements notify.Store. The notifications of the token go with
// it (ON DELETE CASCADE).
func (s *Store) DeleteToken(ctx context.Context, tokenID string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM push_tokens WHERE id = $1::text::uuid`, tokenID); err != nil {
		return postgres.MapError(err)
	}
	return nil
}

// PurgeFinishedBefore implements notify.Store.
func (s *Store) PurgeFinishedBefore(ctx context.Context, before time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM notifications WHERE status <> 'pending' AND finished_at < $1`, before)
	if err != nil {
		return 0, postgres.MapError(err)
	}
	return int(tag.RowsAffected()), nil
}
