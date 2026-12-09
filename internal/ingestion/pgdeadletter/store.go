// Package pgdeadletter keeps dead letters in PostgreSQL.
package pgdeadletter

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/ingestion"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

const maxTopicBytes = 512

const maxPayloadBytes = 8192

const maxCodeBytes = 100

const maxReasonBytes = 500

// Store is a PostgreSQL-backed ingestion.DeadLetter.
type Store struct {
	pool *pgxpool.Pool
}

var _ ingestion.DeadLetter = (*Store)(nil)

// New creates a Store on pool.
func New(pool *pgxpool.Pool) (*Store, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	return &Store{pool: pool}, nil
}

// Put stores a dead letter. Everything that could make the insert fail is
// made safe first, because a dead letter that cannot be stored would leave
// its message unacknowledged and redelivered forever: text is made valid
// UTF-8 without NUL characters, and topic, code, reason and payload are cut
// to the size limits of the table. A payload that had to be cut is noted in
// the reason.
func (s *Store) Put(ctx context.Context, e ingestion.DeadLetterEntry) error {
	topic := clean(e.Topic, maxTopicBytes)
	code := clean(e.Code, maxCodeBytes)
	if code == "" {
		code = "unknown"
	}
	reason := clean(e.Reason, maxReasonBytes)

	payload := e.Payload
	if len(payload) > maxPayloadBytes {
		payload = payload[:maxPayloadBytes]
		reason = clean(reason+" (payload truncated)", maxReasonBytes)
	}
	if payload == nil {
		payload = []byte{}
	}

	at := e.At
	if at.IsZero() {
		at = time.Now()
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO dead_letters (created_at, topic, payload, code, reason)
		VALUES ($1, $2, $3, $4, $5)`, at.UTC(), topic, payload, code, reason)
	if err != nil {
		return postgres.MapError(err)
	}
	return nil
}

// Entry is a stored dead letter.
type Entry struct {
	ID        int64
	CreatedAt time.Time
	Topic     string
	Payload   []byte
	Code      string
	Reason    string
	Replayed  bool
}

// List returns up to limit dead letters with an ID above afterID, oldest
// first. Use the ID of the last entry as afterID for the next page.
func (s *Store) List(ctx context.Context, afterID int64, limit int) ([]Entry, error) {
	if limit < 1 || limit > 1000 {
		return nil, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be from 1 to 1000")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, created_at, topic, payload, code, reason, replayed_at IS NOT NULL
		FROM dead_letters
		WHERE id > $1
		ORDER BY id
		LIMIT $2`, afterID, limit)
	if err != nil {
		return nil, postgres.MapError(err)
	}
	defer rows.Close()

	var out []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.CreatedAt, &e.Topic, &e.Payload, &e.Code, &e.Reason, &e.Replayed); err != nil {
			return nil, postgres.MapError(err)
		}
		e.CreatedAt = e.CreatedAt.UTC()
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, postgres.MapError(err)
	}
	return out, nil
}

// PurgeBefore deletes the dead letters created before the given time and
// returns how many there were.
func (s *Store) PurgeBefore(ctx context.Context, before time.Time) (int, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM dead_letters WHERE created_at < $1`, before.UTC())
	if err != nil {
		return 0, postgres.MapError(err)
	}
	return int(tag.RowsAffected()), nil
}

// clean makes s valid UTF-8 without NUL characters and at most limit bytes
// long, cutting only between characters.
func clean(s string, limit int) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", "\uFFFD"), "\uFFFD")
	if len(s) <= limit {
		return s
	}
	s = s[:limit]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
