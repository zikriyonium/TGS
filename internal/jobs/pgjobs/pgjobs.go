// Package pgjobs implements the job state and the job locks on PostgreSQL.
package pgjobs

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/jobs"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

// State keeps job progress in the job_state table.
type State struct {
	pool *pgxpool.Pool
}

var _ jobs.State = (*State)(nil)

// NewState creates a State on pool.
func NewState(pool *pgxpool.Pool) (*State, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	return &State{pool: pool}, nil
}

// Get implements jobs.State.
func (s *State) Get(ctx context.Context, name string) (time.Time, bool, error) {
	var value time.Time
	err := s.pool.QueryRow(ctx, `SELECT value FROM job_state WHERE name = $1`, name).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, postgres.MapError(err)
	}
	return value.UTC(), true, nil
}

// Set implements jobs.State.
func (s *State) Set(ctx context.Context, name string, value time.Time) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO job_state (name, value) VALUES ($1, $2)
		ON CONFLICT (name) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, name, value)
	if err != nil {
		return postgres.MapError(err)
	}
	return nil
}

// Locker takes PostgreSQL session-level advisory locks, so that several
// instances of the worker run each job only once at a time. A lock lives as
// long as the database connection that holds it, so it is released even if the
// worker crashes. Holding a lock occupies one pooled connection.
type Locker struct {
	pool *pgxpool.Pool
}

var _ jobs.Locker = (*Locker)(nil)

// NewLocker creates a Locker on pool.
func NewLocker(pool *pgxpool.Pool) (*Locker, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	return &Locker{pool: pool}, nil
}

// TryLock implements jobs.Locker.
func (l *Locker) TryLock(ctx context.Context, name string) (func(), bool, error) {
	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		return nil, false, postgres.MapError(err)
	}

	var acquired bool
	err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1::text, 42))`, name).Scan(&acquired)
	if err != nil {
		conn.Release()
		return nil, false, postgres.MapError(err)
	}
	if !acquired {
		conn.Release()
		return nil, false, nil
	}

	release := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1::text, 42))`, name); err != nil {
			// The lock might still be held. Closing the connection frees it;
			// the connection must not go back into the pool.
			_ = conn.Hijack().Close(ctx)
			return
		}
		conn.Release()
	}
	return release, true, nil
}
