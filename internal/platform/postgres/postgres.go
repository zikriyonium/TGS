// Package postgres provides the PostgreSQL connection pool, a transaction
// helper and the error classification shared by the database-backed stores.
package postgres

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/observability"
)

const defaultMaxConns = 10

const maxAllowedConns = 200

const defaultConnectTimeout = 10 * time.Second

const defaultStatementTimeout = 30 * time.Second

// Options configures Connect.
type Options struct {
	// URL is the connection string, for example
	// postgres://user:password@host:5432/dbname?sslmode=verify-full. It
	// carries a secret and must come from the environment or a secret store.
	URL string

	// MaxConns bounds the pool size. Zero selects 10; the maximum is 200.
	MaxConns int32

	// ConnectTimeout bounds one connection attempt. Zero selects 10 seconds.
	ConnectTimeout time.Duration

	// StatementTimeout is applied to every session so that a runaway query
	// is cancelled by the server. Zero selects 30 seconds.
	StatementTimeout time.Duration
}

// Connect opens a connection pool and checks that the database answers.
func Connect(ctx context.Context, opts Options) (*pgxpool.Pool, error) {
	if strings.TrimSpace(opts.URL) == "" {
		return nil, apperr.New(apperr.KindInvalid, "database_config_invalid", "database URL must not be empty")
	}
	if opts.MaxConns < 0 || opts.MaxConns > maxAllowedConns || opts.ConnectTimeout < 0 || opts.StatementTimeout < 0 {
		return nil, apperr.New(apperr.KindInvalid, "database_config_invalid", "database pool options are out of range")
	}
	if opts.MaxConns == 0 {
		opts.MaxConns = defaultMaxConns
	}
	if opts.ConnectTimeout == 0 {
		opts.ConnectTimeout = defaultConnectTimeout
	}
	if opts.StatementTimeout == 0 {
		opts.StatementTimeout = defaultStatementTimeout
	}

	cfg, err := pgxpool.ParseConfig(opts.URL)
	if err != nil {
		// The parse error can quote parts of the URL, so it is not wrapped.
		return nil, apperr.New(apperr.KindInvalid, "database_config_invalid", "database URL is not valid")
	}
	cfg.MaxConns = opts.MaxConns
	cfg.ConnConfig.ConnectTimeout = opts.ConnectTimeout
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(opts.StatementTimeout.Milliseconds(), 10)
	cfg.ConnConfig.RuntimeParams["application_name"] = "tgs"

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, MapError(err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, MapError(err)
	}
	return pool, nil
}

// HealthCheck returns a readiness check that pings the database.
func HealthCheck(pool *pgxpool.Pool) observability.Check {
	return func(ctx context.Context) error {
		return pool.Ping(ctx)
	}
}

// Beginner starts transactions. *pgxpool.Pool implements it.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Tx runs fn in a transaction. The transaction is committed when fn returns
// nil and rolled back otherwise. Errors are classified with MapError;
// errors that are already apperr errors are returned unchanged.
func Tx(ctx context.Context, db Beginner, fn func(tx pgx.Tx) error) error {
	return MapError(pgx.BeginFunc(ctx, db, fn))
}

// SQLState returns the SQLSTATE code of a PostgreSQL error, or "" when err is
// not one.
func SQLState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// Constraint returns the name of the constraint (or unique index) a
// PostgreSQL error refers to, or "" when there is none.
func Constraint(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.ConstraintName
	}
	return ""
}

// IsPartitionMissing reports whether err is the error PostgreSQL raises when a
// row has no matching partition.
func IsPartitionMissing(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) &&
		pgErr.Code == "23514" &&
		strings.Contains(pgErr.Message, "no partition of relation")
}

// MapError classifies a database error as an apperr error. Messages are safe
// to show to callers; the original error stays in the cause for logs. Errors
// that are already classified are returned unchanged.
func MapError(err error) error {
	if err == nil {
		return nil
	}
	var classified *apperr.Error
	if errors.As(err, &classified) {
		return err
	}

	switch {
	case errors.Is(err, context.Canceled):
		return apperr.Wrap(apperr.KindCanceled, "database_canceled", "database operation was canceled", err)
	case errors.Is(err, context.DeadlineExceeded):
		return apperr.Wrap(apperr.KindTimeout, "database_timeout", "database operation timed out", err)
	case errors.Is(err, pgx.ErrNoRows):
		return apperr.Wrap(apperr.KindNotFound, "database_not_found", "record not found", err)
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		code := pgErr.Code
		switch {
		case code == "23505" || code == "23P01":
			return apperr.Wrap(apperr.KindConflict, "database_conflict", "the record conflicts with an existing one", err)
		case IsPartitionMissing(err):
			return apperr.Wrap(apperr.KindUnavailable, "database_partition_missing", "storage for this time period is not available yet", err)
		case strings.HasPrefix(code, "22") || strings.HasPrefix(code, "23"):
			return apperr.Wrap(apperr.KindInvalid, "database_constraint_violation", "the data violates a database rule", err)
		case code == "40001" || code == "40P01":
			return apperr.Wrap(apperr.KindUnavailable, "database_serialization_failure", "the database asked to retry the operation", err)
		case code == "57014":
			return apperr.Wrap(apperr.KindTimeout, "database_timeout", "database operation timed out", err)
		case strings.HasPrefix(code, "08") || strings.HasPrefix(code, "53") || strings.HasPrefix(code, "57P"):
			return apperr.Wrap(apperr.KindUnavailable, "database_unavailable", "the database is temporarily unavailable", err)
		}
		return apperr.Wrap(apperr.KindInternal, "database_error", "database error", err)
	}

	var connectErr *pgconn.ConnectError
	var netErr net.Error
	if errors.As(err, &connectErr) || errors.As(err, &netErr) {
		return apperr.Wrap(apperr.KindUnavailable, "database_unavailable", "the database is temporarily unavailable", err)
	}
	return apperr.Wrap(apperr.KindInternal, "database_error", "database error", err)
}
