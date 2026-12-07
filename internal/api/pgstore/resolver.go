package pgstore

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
)

// Resolver loads a caller's role assignments from the database. It
// implements identity.PrincipalResolver.
type Resolver struct {
	pool *pgxpool.Pool
}

var _ identity.PrincipalResolver = (*Resolver)(nil)

// NewResolver creates a Resolver on pool.
func NewResolver(pool *pgxpool.Pool) (*Resolver, error) {
	if pool == nil {
		return nil, apperr.New(apperr.KindInvalid, "store_config_invalid", "database pool must not be nil")
	}
	return &Resolver{pool: pool}, nil
}

// Resolve returns the principal of the token subject. A subject without any
// active assignment resolves to a principal without assignments: signed in,
// but with no access.
func (r *Resolver) Resolve(ctx context.Context, claims identity.Claims) (authz.Principal, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT role, station_id::text
		FROM role_assignments
		WHERE subject = $1 AND revoked_at IS NULL
		ORDER BY id`, claims.Subject)
	if err != nil {
		return authz.Principal{}, postgres.MapError(err)
	}
	defer rows.Close()

	p := authz.Principal{ID: claims.Subject}
	for rows.Next() {
		var role string
		var station *string
		if err := rows.Scan(&role, &station); err != nil {
			return authz.Principal{}, postgres.MapError(err)
		}
		scope := authz.Global()
		if station != nil {
			scope = authz.Station(*station)
		}
		p.Assignments = append(p.Assignments, authz.Assignment{Role: authz.Role(role), Scope: scope})
	}
	if err := rows.Err(); err != nil {
		return authz.Principal{}, postgres.MapError(err)
	}
	return p, nil
}
