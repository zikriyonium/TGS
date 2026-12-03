package identity

import (
	"context"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

type jwksServer struct {
	srv    *httptest.Server
	hits   atomic.Int32
	mu     sync.Mutex
	status int
	body   []byte
}

func newJWKSServer(t *testing.T, body []byte) *jwksServer {
	t.Helper()
	s := &jwksServer{status: http.StatusOK, body: body}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.hits.Add(1)
		s.mu.Lock()
		status, b := s.status, s.body
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(b)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *jwksServer) set(status int, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
	s.body = body
}

func jwksBody(t *testing.T, kid string, key *rsa.PrivateKey) []byte {
	t.Helper()
	return jwks(t, jwk(kid, "sig", "RS256", &key.PublicKey))
}

func newRemote(t *testing.T, s *jwksServer, clk clock.Clock) *RemoteKeySet {
	t.Helper()
	r, err := NewRemoteKeySet(RemoteConfig{URL: s.srv.URL, AllowInsecureHTTP: true}, clk)
	if err != nil {
		t.Fatalf("NewRemoteKeySet() error = %v", err)
	}
	return r
}

func TestRemoteLoadsOnceAndCaches(t *testing.T) {
	a, _ := testKeys(t)
	srv := newJWKSServer(t, jwksBody(t, "kid-a", a))
	r := newRemote(t, srv, clock.NewFake(testNow))

	for i := 0; i < 3; i++ {
		if _, err := r.Key(context.Background(), "kid-a"); err != nil {
			t.Fatalf("Key() error = %v", err)
		}
	}
	if got := srv.hits.Load(); got != 1 {
		t.Fatalf("fetches = %d, want 1", got)
	}
}

func TestRemoteRefreshesAfterTTL(t *testing.T) {
	a, _ := testKeys(t)
	srv := newJWKSServer(t, jwksBody(t, "kid-a", a))
	clk := clock.NewFake(testNow)
	r := newRemote(t, srv, clk)

	if _, err := r.Key(context.Background(), "kid-a"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(9 * time.Minute)
	if _, err := r.Key(context.Background(), "kid-a"); err != nil {
		t.Fatal(err)
	}
	if got := srv.hits.Load(); got != 1 {
		t.Fatalf("fetches before TTL = %d, want 1", got)
	}

	clk.Advance(2 * time.Minute)
	if _, err := r.Key(context.Background(), "kid-a"); err != nil {
		t.Fatal(err)
	}
	if got := srv.hits.Load(); got != 2 {
		t.Fatalf("fetches after TTL = %d, want 2", got)
	}
}

func TestRemoteUnknownKeyIDsAreRateLimited(t *testing.T) {
	a, _ := testKeys(t)
	srv := newJWKSServer(t, jwksBody(t, "kid-a", a))
	clk := clock.NewFake(testNow)
	r := newRemote(t, srv, clk)
	ctx := context.Background()

	if _, err := r.Key(ctx, "kid-a"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		_, err := r.Key(ctx, "kid-zzz")
		if apperr.CodeOf(err) != "key_unknown" {
			t.Fatalf("unknown kid error = %v, want key_unknown", err)
		}
	}
	if got := srv.hits.Load(); got != 1 {
		t.Fatalf("unknown key IDs inside the gap caused %d fetches, want 1", got)
	}

	clk.Advance(31 * time.Second)
	for i := 0; i < 5; i++ {
		if _, err := r.Key(ctx, "kid-zzz"); apperr.CodeOf(err) != "key_unknown" {
			t.Fatalf("unknown kid error = %v, want key_unknown", err)
		}
	}
	if got := srv.hits.Load(); got != 2 {
		t.Fatalf("fetches = %d, want 2 (one refresh after the gap)", got)
	}
}

func TestRemotePicksUpRotatedKey(t *testing.T) {
	a, b := testKeys(t)
	srv := newJWKSServer(t, jwksBody(t, "kid-a", a))
	clk := clock.NewFake(testNow)
	r := newRemote(t, srv, clk)
	ctx := context.Background()

	if _, err := r.Key(ctx, "kid-a"); err != nil {
		t.Fatal(err)
	}

	srv.set(http.StatusOK, jwksBody(t, "kid-b", b))
	clk.Advance(31 * time.Second)
	got, err := r.Key(ctx, "kid-b")
	if err != nil {
		t.Fatalf("rotated key not found: %v", err)
	}
	if got.N.Cmp(b.PublicKey.N) != 0 {
		t.Fatal("returned key is not the rotated key")
	}
}

func TestRemoteServesStaleKeysWhenProviderIsDown(t *testing.T) {
	a, _ := testKeys(t)
	srv := newJWKSServer(t, jwksBody(t, "kid-a", a))
	clk := clock.NewFake(testNow)
	r := newRemote(t, srv, clk)
	ctx := context.Background()

	if _, err := r.Key(ctx, "kid-a"); err != nil {
		t.Fatal(err)
	}

	srv.set(http.StatusInternalServerError, nil)
	clk.Advance(11 * time.Minute)
	if _, err := r.Key(ctx, "kid-a"); err != nil {
		t.Fatalf("stale key should still be served while the provider is down: %v", err)
	}

	clk.Advance(2 * time.Hour)
	_, err := r.Key(ctx, "kid-a")
	if apperr.KindOf(err) != apperr.KindUnavailable {
		t.Fatalf("kind = %v, want unavailable once the cache is too old (err=%v)", apperr.KindOf(err), err)
	}
}

func TestRemoteInitialFailureThenRecovery(t *testing.T) {
	a, _ := testKeys(t)
	srv := newJWKSServer(t, nil)
	srv.set(http.StatusInternalServerError, nil)
	clk := clock.NewFake(testNow)
	r := newRemote(t, srv, clk)
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		_, err := r.Key(ctx, "kid-a")
		if apperr.KindOf(err) != apperr.KindUnavailable {
			t.Fatalf("attempt %d: kind = %v, want unavailable", i, apperr.KindOf(err))
		}
	}
	if got := srv.hits.Load(); got != 1 {
		t.Fatalf("fetches = %d, want 1 (second call must be rate limited)", got)
	}

	srv.set(http.StatusOK, jwksBody(t, "kid-a", a))
	clk.Advance(31 * time.Second)
	if _, err := r.Key(ctx, "kid-a"); err != nil {
		t.Fatalf("Key() after recovery error = %v", err)
	}
}

func TestRemoteRejectsBadResponses(t *testing.T) {
	clk := clock.NewFake(testNow)

	badJSON := newJWKSServer(t, []byte("nope"))
	_, err := newRemote(t, badJSON, clk).Key(context.Background(), "kid-a")
	if apperr.KindOf(err) != apperr.KindUnavailable || apperr.CodeOf(err) != "jwks_invalid_response" {
		t.Errorf("bad JSON: kind=%v code=%q", apperr.KindOf(err), apperr.CodeOf(err))
	}

	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	t.Cleanup(redirect.Close)
	rs, err := NewRemoteKeySet(RemoteConfig{URL: redirect.URL, AllowInsecureHTTP: true}, clk)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Key(context.Background(), "kid-a"); apperr.KindOf(err) != apperr.KindUnavailable {
		t.Errorf("redirect: kind = %v, want unavailable", apperr.KindOf(err))
	}
}

func TestRemoteColdStartFetchesOnce(t *testing.T) {
	a, _ := testKeys(t)
	srv := newJWKSServer(t, jwksBody(t, "kid-a", a))
	r := newRemote(t, srv, clock.NewFake(testNow))

	var failures atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.Key(context.Background(), "kid-a"); err != nil {
				failures.Add(1)
			}
		}()
	}
	wg.Wait()

	if failures.Load() != 0 {
		t.Fatalf("%d lookups failed", failures.Load())
	}
	if got := srv.hits.Load(); got != 1 {
		t.Fatalf("concurrent cold start made %d fetches, want 1", got)
	}
}

func TestNewRemoteKeySetValidation(t *testing.T) {
	tests := []struct {
		name string
		cfg  RemoteConfig
	}{
		{"empty url", RemoteConfig{}},
		{"relative url", RemoteConfig{URL: "/certs"}},
		{"http without opt-in", RemoteConfig{URL: "http://auth.example.org/certs"}},
		{"ftp", RemoteConfig{URL: "ftp://auth.example.org/certs"}},
		{"negative ttl", RemoteConfig{URL: "https://auth.example.org/certs", TTL: -time.Second}},
		{"gap above ttl", RemoteConfig{URL: "https://auth.example.org/certs", TTL: time.Minute, MinRefreshGap: time.Hour}},
		{"max stale below ttl", RemoteConfig{URL: "https://auth.example.org/certs", TTL: time.Hour, MaxStale: time.Minute}},
	}
	for _, tt := range tests {
		if _, err := NewRemoteKeySet(tt.cfg, nil); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid", tt.name, err)
		}
	}

	if _, err := NewRemoteKeySet(RemoteConfig{URL: "https://auth.example.org/certs"}, nil); err != nil {
		t.Errorf("valid config rejected: %v", err)
	}
}

func TestVerifierWithRemoteKeys(t *testing.T) {
	a, _ := testKeys(t)
	srv := newJWKSServer(t, jwksBody(t, "kid-a", a))
	clk := clock.NewFake(testNow)
	v, err := NewVerifier(Config{Issuer: testIssuer, Audience: testAudience}, newRemote(t, srv, clk), clk)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := v.Verify(context.Background(), signToken(t, a, validHeader(), validClaims())); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestVerifierReportsUnavailableProvider(t *testing.T) {
	a, _ := testKeys(t)
	srv := newJWKSServer(t, nil)
	srv.set(http.StatusInternalServerError, nil)
	clk := clock.NewFake(testNow)
	v, err := NewVerifier(Config{Issuer: testIssuer, Audience: testAudience}, newRemote(t, srv, clk), clk)
	if err != nil {
		t.Fatal(err)
	}

	_, err = v.Verify(context.Background(), signToken(t, a, validHeader(), validClaims()))
	if apperr.KindOf(err) != apperr.KindUnavailable {
		t.Fatalf("kind = %v, want unavailable (err=%v)", apperr.KindOf(err), err)
	}
}
