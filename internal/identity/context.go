package identity

import (
	"context"

	"github.com/zikriyonium/TGS/internal/authz"
)

// ContextWithPrincipal returns a context that carries an authenticated
// principal and its token claims, exactly as Authenticate stores them. It
// exists for tests and local development tools; production code receives
// these values from Authenticate.
func ContextWithPrincipal(ctx context.Context, p authz.Principal, c Claims) context.Context {
	ctx = context.WithValue(ctx, claimsKey, c)
	return context.WithValue(ctx, principalKey, p)
}
