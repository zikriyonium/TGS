package identity

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

var okHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
})

type errResolver struct {
	err error
}

func (e errResolver) Resolve(context.Context, Claims) (authz.Principal, error) {
	return authz.Principal{}, e.err
}

func farmerResolver() PrincipalResolver {
	return NewStaticResolver(map[string][]authz.Assignment{
		"user-1": {{Role: authz.RoleFarmer, Scope: authz.Station("S1")}},
	})
}

func authChain(t *testing.T, v *Verifier, resolver PrincipalResolver, next http.Handler) http.Handler {
	t.Helper()
	mw, err := Authenticate(v, resolver, nil)
	if err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}
	return mw(next)
}

func serve(h http.Handler, method, path, authHeader string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q is not JSON: %v", rec.Body.String(), err)
	}
	detail, _ := body["error"].(map[string]any)
	code, _ := detail["code"].(string)
	return code
}

func TestAuthenticateRejectsMissingOrMalformedHeader(t *testing.T) {
	h := authChain(t, newVerifier(t), farmerResolver(), okHandler)

	for _, header := range []string{"", "Basic dXNlcjpwYXNz", "Bearer", "Bearer   ", "Token abc"} {
		rec := serve(h, http.MethodGet, "/", header)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("header %q: status = %d, want 401", header, rec.Code)
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
			t.Errorf("header %q: WWW-Authenticate = %q, want Bearer", header, got)
		}
		if got := errorCode(t, rec); got != "unauthenticated" {
			t.Errorf("header %q: code = %q, want unauthenticated", header, got)
		}
	}
}

func TestAuthenticateRejectsInvalidAndExpiredTokens(t *testing.T) {
	h := authChain(t, newVerifier(t), farmerResolver(), okHandler)

	rec := serve(h, http.MethodGet, "/", "Bearer not.a.jwt")
	if rec.Code != http.StatusUnauthorized || errorCode(t, rec) != "token_invalid" {
		t.Errorf("invalid token: status=%d code=%q", rec.Code, errorCode(t, rec))
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer error="invalid_token"` {
		t.Errorf("WWW-Authenticate = %q", got)
	}
	if strings.Contains(rec.Body.String(), "not.a.jwt") {
		t.Errorf("response echoes the token: %s", rec.Body.String())
	}

	expired := tokenWith(t, func(c map[string]any) {
		c["exp"] = float64(testNow.Add(-time.Minute).Unix())
	})
	rec = serve(h, http.MethodGet, "/", "Bearer "+expired)
	if rec.Code != http.StatusUnauthorized || errorCode(t, rec) != "token_expired" {
		t.Errorf("expired token: status=%d code=%q", rec.Code, errorCode(t, rec))
	}
}

func TestAuthenticateAcceptsValidToken(t *testing.T) {
	var gotPrincipal authz.Principal
	var gotClaims Claims
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPrincipal, _ = PrincipalFromContext(r.Context())
		gotClaims, _ = ClaimsFromContext(r.Context())
		w.WriteHeader(http.StatusNoContent)
	})
	h := authChain(t, newVerifier(t), farmerResolver(), next)

	for _, scheme := range []string{"Bearer", "bearer", "BEARER"} {
		gotPrincipal, gotClaims = authz.Principal{}, Claims{}
		rec := serve(h, http.MethodGet, "/", scheme+" "+tokenWith(t, nil))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("scheme %q: status = %d, want 204", scheme, rec.Code)
		}
		if gotPrincipal.ID != "user-1" || !gotPrincipal.Can(authz.PermTelemetryRead, authz.Station("S1")) {
			t.Fatalf("scheme %q: unexpected principal %+v", scheme, gotPrincipal)
		}
		if gotClaims.Email != "farmer@example.org" {
			t.Fatalf("scheme %q: unexpected claims %+v", scheme, gotClaims)
		}
	}
}

func TestAuthenticateKeySetUnavailableIs503(t *testing.T) {
	down := apperr.New(apperr.KindUnavailable, "jwks_down", "identity provider unreachable")
	v, err := NewVerifier(Config{Issuer: testIssuer, Audience: testAudience}, failingKeys{err: down}, clock.NewFake(testNow))
	if err != nil {
		t.Fatal(err)
	}
	h := authChain(t, v, farmerResolver(), okHandler)

	rec := serve(h, http.MethodGet, "/", "Bearer "+tokenWith(t, nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "5" {
		t.Fatalf("Retry-After = %q, want 5", got)
	}
}

func TestAuthenticateResolverFailures(t *testing.T) {
	down := apperr.New(apperr.KindUnavailable, "db_down", "assignment store unavailable")
	h := authChain(t, newVerifier(t), errResolver{err: down}, okHandler)
	rec := serve(h, http.MethodGet, "/", "Bearer "+tokenWith(t, nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("unavailable resolver: status = %d, want 503", rec.Code)
	}

	h = authChain(t, newVerifier(t), errResolver{err: context.Canceled}, okHandler)
	rec = serve(h, http.MethodGet, "/", "Bearer "+tokenWith(t, nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("canceled resolver: status = %d, want 503", rec.Code)
	}

	boom := apperr.New(apperr.KindInternal, "boom", "something broke")
	h = authChain(t, newVerifier(t), errResolver{err: boom}, okHandler)
	rec = serve(h, http.MethodGet, "/", "Bearer "+tokenWith(t, nil))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("internal resolver error: status = %d, want 500", rec.Code)
	}
}

func TestAuthenticateConstructorValidation(t *testing.T) {
	if _, err := Authenticate(nil, farmerResolver(), nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("nil verifier: err = %v, want invalid", err)
	}
	if _, err := Authenticate(newVerifier(t), nil, nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("nil resolver: err = %v, want invalid", err)
	}
}

func stationScope(r *http.Request) authz.Scope {
	return authz.Station(r.PathValue("station"))
}

func protectedMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("GET /stations/{station}/telemetry",
		RequirePermission(authz.PermTelemetryRead, stationScope)(okHandler))
	mux.Handle("POST /stations/{station}/commands",
		RequirePermission(authz.PermCommandIssue, stationScope)(okHandler))
	return mux
}

func TestRequirePermission(t *testing.T) {
	h := authChain(t, newVerifier(t), farmerResolver(), protectedMux())
	auth := "Bearer " + tokenWith(t, nil)

	tests := []struct {
		name   string
		method string
		path   string
		want   int
	}{
		{"farmer reads own station", http.MethodGet, "/stations/S1/telemetry", http.StatusNoContent},
		{"farmer denied on other station", http.MethodGet, "/stations/S2/telemetry", http.StatusForbidden},
		{"farmer cannot issue commands", http.MethodPost, "/stations/S1/commands", http.StatusForbidden},
	}
	for _, tt := range tests {
		rec := serve(h, tt.method, tt.path, auth)
		if rec.Code != tt.want {
			t.Errorf("%s: status = %d, want %d", tt.name, rec.Code, tt.want)
		}
		if tt.want == http.StatusForbidden && errorCode(t, rec) != "permission_denied" {
			t.Errorf("%s: code = %q, want permission_denied", tt.name, errorCode(t, rec))
		}
	}
}

func TestRequirePermissionDeniesUnknownSubject(t *testing.T) {
	h := authChain(t, newVerifier(t), NewStaticResolver(nil), protectedMux())
	rec := serve(h, http.MethodGet, "/stations/S1/telemetry", "Bearer "+tokenWith(t, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 for an authenticated subject without assignments", rec.Code)
	}
}

func TestRequirePermissionWithoutAuthenticateIs401(t *testing.T) {
	rec := serve(protectedMux(), http.MethodGet, "/stations/S1/telemetry", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestStaticResolverCopiesInput(t *testing.T) {
	in := map[string][]authz.Assignment{
		"user-1": {{Role: authz.RoleFarmer, Scope: authz.Station("S1")}},
	}
	r := NewStaticResolver(in)
	in["user-1"][0].Scope = authz.Station("S2")

	p, err := r.Resolve(context.Background(), Claims{Subject: "user-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Can(authz.PermTelemetryRead, authz.Station("S1")) || p.Can(authz.PermTelemetryRead, authz.Station("S2")) {
		t.Fatal("resolver must not be affected by changes to the input map")
	}
}
