package identity

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
)

// PrincipalResolver turns verified token claims into a Principal by loading
// the subject's role assignments (from the database in production).
//
// A subject without any assignment must resolve to a Principal with no
// assignments, not to an error: the person is authenticated but has no
// access.
type PrincipalResolver interface {
	Resolve(ctx context.Context, claims Claims) (authz.Principal, error)
}

type contextKey int

const (
	principalKey contextKey = iota
	claimsKey
)

// PrincipalFromContext returns the authenticated principal stored by
// Authenticate.
func PrincipalFromContext(ctx context.Context) (authz.Principal, bool) {
	p, ok := ctx.Value(principalKey).(authz.Principal)
	return p, ok
}

// ClaimsFromContext returns the verified token claims stored by Authenticate.
func ClaimsFromContext(ctx context.Context) (Claims, bool) {
	c, ok := ctx.Value(claimsKey).(Claims)
	return c, ok
}

// Authenticate returns middleware that requires a valid
// "Authorization: Bearer <token>" header, verifies the token, resolves the
// principal and stores both in the request context.
//
// Responses: 401 with a WWW-Authenticate challenge for a missing or invalid
// token, 503 when the identity provider or the assignment store is
// unavailable, 500 otherwise. A nil logger uses slog.Default().
func Authenticate(v *Verifier, resolver PrincipalResolver, logger *slog.Logger) (func(http.Handler) http.Handler, error) {
	if v == nil {
		return nil, apperr.New(apperr.KindInvalid, "identity_config_invalid", "token verifier must not be nil")
	}
	if resolver == nil {
		return nil, apperr.New(apperr.KindInvalid, "identity_config_invalid", "principal resolver must not be nil")
	}
	if logger == nil {
		logger = slog.Default()
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := bearerToken(r)
			if !ok {
				w.Header().Set("WWW-Authenticate", "Bearer")
				httpx.WriteError(w, apperr.New(apperr.KindUnauthenticated, "unauthenticated", "authentication required"))
				return
			}

			claims, err := v.Verify(r.Context(), token)
			if err != nil {
				fail(w, r, logger, err)
				return
			}
			principal, err := resolver.Resolve(r.Context(), claims)
			if err != nil {
				fail(w, r, logger, err)
				return
			}

			ctx := context.WithValue(r.Context(), claimsKey, claims)
			ctx = context.WithValue(ctx, principalKey, principal)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}, nil
}

// RequirePermission returns middleware that allows the request only if the
// authenticated principal holds perm on the scope returned by scopeOf. A nil
// scopeOf means the global scope. It must run after Authenticate.
func RequirePermission(perm authz.Permission, scopeOf func(*http.Request) authz.Scope) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal, ok := PrincipalFromContext(r.Context())
			if !ok {
				w.Header().Set("WWW-Authenticate", "Bearer")
				httpx.WriteError(w, apperr.New(apperr.KindUnauthenticated, "unauthenticated", "authentication required"))
				return
			}

			scope := authz.Global()
			if scopeOf != nil {
				scope = scopeOf(r)
			}
			if err := principal.Require(perm, scope); err != nil {
				httpx.WriteError(w, err)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// StaticResolver is an in-memory PrincipalResolver for tests and local
// development. The database-backed resolver replaces it in production.
type StaticResolver struct {
	assignments map[string][]authz.Assignment
}

var _ PrincipalResolver = (*StaticResolver)(nil)

// NewStaticResolver creates a StaticResolver keyed by token subject. The
// input is copied.
func NewStaticResolver(assignments map[string][]authz.Assignment) *StaticResolver {
	cp := make(map[string][]authz.Assignment, len(assignments))
	for subject, list := range assignments {
		cp[subject] = slices.Clone(list)
	}
	return &StaticResolver{assignments: cp}
}

// Resolve returns the principal for the token subject. Unknown subjects get
// a principal without assignments.
func (s *StaticResolver) Resolve(_ context.Context, claims Claims) (authz.Principal, error) {
	return authz.Principal{
		ID:          claims.Subject,
		Assignments: slices.Clone(s.assignments[claims.Subject]),
	}, nil
}

func bearerToken(r *http.Request) (string, bool) {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

func fail(w http.ResponseWriter, r *http.Request, logger *slog.Logger, err error) {
	switch apperr.KindOf(err) {
	case apperr.KindUnauthenticated:
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		logger.WarnContext(r.Context(), "authentication failed", "code", apperr.CodeOf(err))
	case apperr.KindUnavailable, apperr.KindTimeout, apperr.KindCanceled:
		logger.WarnContext(r.Context(), "authentication dependency unavailable", "code", apperr.CodeOf(err))
	default:
		logger.ErrorContext(r.Context(), "authentication error", "error", err)
	}
	httpx.WriteError(w, err)
}
