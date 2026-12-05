package postgres

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func pgError(code, message string) error {
	return &pgconn.PgError{Code: code, Message: message}
}

func TestMapErrorClassifiesPostgresErrors(t *testing.T) {
	tests := []struct {
		name string
		err  error
		kind apperr.Kind
		code string
	}{
		{"unique violation", pgError("23505", "duplicate"), apperr.KindConflict, "database_conflict"},
		{"exclusion violation", pgError("23P01", "overlap"), apperr.KindConflict, "database_conflict"},
		{"foreign key violation", pgError("23503", "fk"), apperr.KindInvalid, "database_constraint_violation"},
		{"check violation", pgError("23514", "new row violates check constraint"), apperr.KindInvalid, "database_constraint_violation"},
		{"not null violation", pgError("23502", "null"), apperr.KindInvalid, "database_constraint_violation"},
		{"invalid text representation", pgError("22P02", "bad input"), apperr.KindInvalid, "database_constraint_violation"},
		{"missing partition", pgError("23514", `no partition of relation "telemetry_samples" found for row`), apperr.KindUnavailable, "database_partition_missing"},
		{"serialization failure", pgError("40001", "retry"), apperr.KindUnavailable, "database_serialization_failure"},
		{"deadlock", pgError("40P01", "deadlock"), apperr.KindUnavailable, "database_serialization_failure"},
		{"statement timeout", pgError("57014", "canceling statement"), apperr.KindTimeout, "database_timeout"},
		{"connection failure", pgError("08006", "connection failure"), apperr.KindUnavailable, "database_unavailable"},
		{"too many connections", pgError("53300", "too many"), apperr.KindUnavailable, "database_unavailable"},
		{"admin shutdown", pgError("57P01", "shutting down"), apperr.KindUnavailable, "database_unavailable"},
		{"unknown state", pgError("XX000", "internal"), apperr.KindInternal, "database_error"},
		{"wrapped postgres error", fmt.Errorf("insert: %w", pgError("23505", "duplicate")), apperr.KindConflict, "database_conflict"},
		{"context canceled", context.Canceled, apperr.KindCanceled, "database_canceled"},
		{"deadline exceeded", fmt.Errorf("query: %w", context.DeadlineExceeded), apperr.KindTimeout, "database_timeout"},
		{"no rows", pgx.ErrNoRows, apperr.KindNotFound, "database_not_found"},
		{"network error", &net.OpError{Op: "dial", Err: errors.New("connection refused")}, apperr.KindUnavailable, "database_unavailable"},
		{"anything else", errors.New("boom"), apperr.KindInternal, "database_error"},
	}
	for _, tt := range tests {
		got := MapError(tt.err)
		if apperr.KindOf(got) != tt.kind || apperr.CodeOf(got) != tt.code {
			t.Errorf("%s: kind=%v code=%q, want %v/%q", tt.name, apperr.KindOf(got), apperr.CodeOf(got), tt.kind, tt.code)
		}
		if !errors.Is(got, tt.err) {
			t.Errorf("%s: the original error must stay in the chain", tt.name)
		}
	}
}

func TestMapErrorPassesThroughClassifiedErrorsAndNil(t *testing.T) {
	if MapError(nil) != nil {
		t.Fatal("MapError(nil) must be nil")
	}
	original := apperr.New(apperr.KindNotFound, "station_not_found", "station not found")
	if got := MapError(fmt.Errorf("ctx: %w", original)); apperr.CodeOf(got) != "station_not_found" {
		t.Fatalf("a classified error must keep its code, got %q", apperr.CodeOf(got))
	}
}

func TestMapErrorMessagesDoNotLeakDetails(t *testing.T) {
	got := MapError(pgError("23505", `duplicate key value violates unique constraint "secret_name"`))
	if msg := apperr.MessageOf(got); msg != "the record conflicts with an existing one" {
		t.Fatalf("message = %q", msg)
	}
}

func TestSQLStateAndConstraint(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: "23505", ConstraintName: "stations_code_unique"})
	if SQLState(err) != "23505" || Constraint(err) != "stations_code_unique" {
		t.Fatalf("SQLState=%q Constraint=%q", SQLState(err), Constraint(err))
	}
	if SQLState(errors.New("x")) != "" || Constraint(errors.New("x")) != "" {
		t.Fatal("non-PostgreSQL errors must give empty results")
	}
}

func TestIsPartitionMissing(t *testing.T) {
	if !IsPartitionMissing(pgError("23514", `no partition of relation "t" found for row`)) {
		t.Error("missing partition not recognised")
	}
	if IsPartitionMissing(pgError("23514", "new row violates check constraint")) {
		t.Error("an ordinary check violation is not a missing partition")
	}
	if IsPartitionMissing(errors.New("no partition of relation")) {
		t.Error("only PostgreSQL errors can be a missing partition")
	}
}

func TestConnectValidatesOptions(t *testing.T) {
	ctx := context.Background()
	bad := []Options{
		{},
		{URL: "   "},
		{URL: "postgres://u:p@localhost/db", MaxConns: 1000},
		{URL: "postgres://u:p@localhost/db", MaxConns: -1},
		{URL: "postgres://u:p@localhost/db", ConnectTimeout: -time.Second},
		{URL: "postgres://u:p@localhost/db", StatementTimeout: -time.Second},
		{URL: "://not a url"},
	}
	for i, opts := range bad {
		if _, err := Connect(ctx, opts); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("case %d: err = %v, want invalid", i, err)
		}
	}
}

func TestConnectToUnreachableDatabaseIsUnavailable(t *testing.T) {
	_, err := Connect(context.Background(), Options{
		URL:            "postgres://u:p@127.0.0.1:1/db?sslmode=disable",
		ConnectTimeout: 2 * time.Second,
	})
	if apperr.KindOf(err) != apperr.KindUnavailable {
		t.Fatalf("kind = %v, want unavailable (err=%v)", apperr.KindOf(err), err)
	}
}

func TestConnectErrorsDoNotLeakThePassword(t *testing.T) {
	_, err := Connect(context.Background(), Options{URL: "postgres://user:s3cretpass@host:notaport/db"})
	if err == nil {
		t.Fatal("expected an error for an invalid port")
	}
	if got := err.Error(); contains(got, "s3cretpass") {
		t.Fatalf("the error leaks the password: %s", got)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
