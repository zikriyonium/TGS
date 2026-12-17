// Package pgstore is the PostgreSQL implementation of audit.Store,
// audit.Reader and audit.Purger.
package pgstore

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/audit"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

// Store keeps audit events in PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

var (
	_ audit.Store  = (*Store)(nil)
	_ audit.Reader = (*Store)(nil)
	_ audit.Purger = (*Store)(nil)
)

// New creates a Store on pool.
func New(pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	return &Store{pool: pool}, nil
}

// Insert implements audit.Store. The events are written with one statement.
func (s *Store) Insert(ctx context.Context, events []audit.Event) error {
	if len(events) == 0 {
		return nil
	}
	n := len(events)
	at := make([]time.Time, 0, n)
	source := make([]string, 0, n)
	action := make([]string, 0, n)
	actor := make([]string, 0, n)
	station := make([]string, 0, n)
	subject := make([]string, 0, n)
	device := make([]string, 0, n)
	target := make([]string, 0, n)
	details := make([]string, 0, n)

	for _, e := range events {
		if err := e.Validate(); err != nil {
			return err
		}
		d := e.Details
		if d == nil {
			d = map[string]string{}
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return apperr.Wrap(apperr.KindInvalid, "audit_event_invalid", "the details cannot be stored", err)
		}
		at = append(at, e.At.UTC())
		source = append(source, e.Source)
		action = append(action, e.Action)
		actor = append(actor, e.Actor)
		station = append(station, e.Station)
		subject = append(subject, e.Subject)
		device = append(device, e.Device)
		target = append(target, e.Target)
		details = append(details, string(raw))
	}

	_, err := s.pool.Exec(ctx, `
		INSERT INTO audit_events (occurred_at, source, action, actor, station_id, subject, device_id, target, details)
		SELECT t, src, a, NULLIF(ac, ''), NULLIF(st, '')::uuid, NULLIF(su, ''), NULLIF(d, ''), NULLIF(tg, ''), dj::jsonb
		FROM unnest($1::timestamptz[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[], $9::text[])
		     AS u(t, src, a, ac, st, su, d, tg, dj)`,
		at, source, action, actor, station, subject, device, target, details)
	if err != nil {
		return postgres.MapError(err)
	}
	return nil
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func optionalTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// List implements audit.Reader.
func (s *Store) List(ctx context.Context, f audit.Filter, beforeID int64, limit int) ([]audit.Record, error) {
	if limit < 1 || limit > 500 {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to 500")
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, occurred_at, source, action, actor, station_id::text, subject, device_id, target, details::text
		FROM audit_events
		WHERE ($1::bigint = 0 OR id < $1::bigint)
		  AND ($2::text IS NULL OR station_id = $2::text::uuid)
		  AND ($3::text IS NULL OR actor = $3::text)
		  AND ($4::text IS NULL OR action = $4::text)
		  AND ($5::text IS NULL OR subject = $5::text)
		  AND ($6::timestamptz IS NULL OR occurred_at >= $6::timestamptz)
		  AND ($7::timestamptz IS NULL OR occurred_at < $7::timestamptz)
		ORDER BY id DESC
		LIMIT $8`,
		beforeID, optional(f.Station), optional(f.Actor), optional(f.Action), optional(f.Subject),
		optionalTime(f.From), optionalTime(f.To), limit)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []audit.Record
	for rows.Next() {
		var r audit.Record
		var actor, station, subject, device, target *string
		var detailsText string
		if err := rows.Scan(&r.ID, &r.At, &r.Source, &r.Action, &actor, &station, &subject, &device, &target, &detailsText); err != nil {
			return nil, postgres.MapError(err)
		}
		r.At = r.At.UTC()
		for dst, src := range map[*string]*string{&r.Actor: actor, &r.Station: station, &r.Subject: subject, &r.Device: device, &r.Target: target} {
			if src != nil {
				*dst = *src
			}
		}
		r.Details = make(map[string]string)
		if err := json.Unmarshal([]byte(detailsText), &r.Details); err != nil {
			return nil, apperr.Wrap(apperr.KindInternal, "audit_details_corrupt", "stored details are not valid", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}

// PurgeBefore implements audit.Purger. The table only allows deleting while
// the transaction has said that it is the retention job.
func (s *Store) PurgeBefore(ctx context.Context, before time.Time) (int, error) {
	deleted := 0
	err := postgres.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('tgs.audit_purge', 'on', true)`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM audit_events WHERE occurred_at < $1`, before.UTC())
		if err != nil {
			return err
		}
		deleted = int(tag.RowsAffected())
		return nil
	})
	if err != nil {
		return 0, err
	}
	return deleted, nil
}
