package api

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
	"github.com/zikriyonium/TGS/internal/platform/ratelimit"
)

const chainIssuer = "https://auth.example.org/realms/tgs"

const chainAudience = "tgs-api"

func chainSign(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	enc := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	signing := enc(map[string]any{"alg": "RS256", "kid": "k1", "typ": "JWT"}) + "." + enc(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func chainClaims(subject string, exp time.Time) map[string]any {
	c := make(map[string]any)
	c["iss"] = chainIssuer
	c["aud"] = chainAudience
	c["sub"] = subject
	c["iat"] = float64(testNow.Unix())
	c["exp"] = float64(exp.Unix())
	return c
}

func TestFullChainWithRealTokens(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(testNow)

	verifier, err := identity.NewVerifier(identity.Config{Issuer: chainIssuer, Audience: chainAudience},
		identity.NewStaticKeySet(map[string]*rsa.PublicKey{"k1": &key.PublicKey}), clk)
	if err != nil {
		t.Fatal(err)
	}
	resolver := identity.NewStaticResolver(map[string][]authz.Assignment{
		"farmer-1": {{Role: authz.RoleFarmer, Scope: authz.Station(stationA)}},
	})
	authenticate, err := identity.Authenticate(verifier, resolver, nil)
	if err != nil {
		t.Fatal(err)
	}

	h := newHarness(t)
	srv, err := New(Deps{Reader: h.reader, PushTokens: h.tokens, Alerts: h.alerts, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := ratelimit.New(ratelimit.Config{Rate: 1, Burst: 3}, clk)
	if err != nil {
		t.Fatal(err)
	}
	userKey := func(r *http.Request) string {
		if p, ok := identity.PrincipalFromContext(r.Context()); ok {
			return p.ID
		}
		return ""
	}
	handler := httpx.Chain(srv.Routes(), httpx.RequestID, httpx.Recover(nil), authenticate, httpx.RateLimit(limiter, userKey))

	call := func(token, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	farmer := chainSign(t, key, chainClaims("farmer-1", testNow.Add(5*time.Minute)))

	rec := call(farmer, "/v1/stations")
	var page struct {
		Items []struct {
			Code string `json:"code"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || len(page.Items) != 1 || page.Items[0].Code != "TANZILAAAA" {
		t.Fatalf("farmer with a valid token: %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Request-Id") == "" {
		t.Fatal("every response must carry a request ID")
	}

	if rec := call(farmer, "/v1/stations/"+stationB); rec.Code != 404 {
		t.Fatalf("the farmer must not see station B: %d", rec.Code)
	}

	if rec := call("", "/v1/me"); rec.Code != 401 || rec.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("no token: %d %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}

	expired := chainSign(t, key, chainClaims("farmer-1", testNow.Add(-time.Hour)))
	if rec := call(expired, "/v1/me"); rec.Code != 401 || !contains(rec.Body.String(), "token_expired") {
		t.Fatalf("expired token: %d %s", rec.Code, rec.Body.String())
	}

	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	forged := chainSign(t, other, chainClaims("farmer-1", testNow.Add(time.Minute)))
	if rec := call(forged, "/v1/me"); rec.Code != 401 {
		t.Fatalf("a token signed with another key must be refused: %d", rec.Code)
	}

	nobody := chainSign(t, key, chainClaims("someone-new", testNow.Add(time.Minute)))
	rec = call(nobody, "/v1/stations")
	if rec.Code != 200 || !contains(rec.Body.String(), `"items":[]`) {
		t.Fatalf("a signed-in user without assignments sees nothing but is not an error: %d %s", rec.Code, rec.Body.String())
	}

	// farmer-1 has used 2 of the 3 allowed requests before the loop below.
	var last *httptest.ResponseRecorder
	for i := 0; i < 3; i++ {
		last = call(farmer, "/v1/me")
	}
	if last.Code != http.StatusTooManyRequests || last.Header().Get("Retry-After") == "" {
		t.Fatalf("the per-user rate limit must apply after authentication: %d", last.Code)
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
