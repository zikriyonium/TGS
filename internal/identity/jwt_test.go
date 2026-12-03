package identity

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

const testIssuer = "https://auth.example.org/realms/tgs"

const testAudience = "tgs-api"

var testNow = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

var keyOnce sync.Once

var keyA *rsa.PrivateKey

var keyB *rsa.PrivateKey

func testKeys(t *testing.T) (*rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	keyOnce.Do(func() {
		var err error
		if keyA, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		if keyB, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
	})
	return keyA, keyB
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func signToken(t *testing.T, key *rsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	signing := b64(mustJSON(t, header)) + "." + b64(mustJSON(t, claims))
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + b64(sig)
}

func validHeader() map[string]any {
	return map[string]any{"alg": "RS256", "kid": "kid-a", "typ": "JWT"}
}

func validClaims() map[string]any {
	c := map[string]any{}
	c["iss"] = testIssuer
	c["aud"] = testAudience
	c["sub"] = "user-1"
	c["exp"] = float64(testNow.Add(5 * time.Minute).Unix())
	c["iat"] = float64(testNow.Unix())
	c["email"] = "farmer@example.org"
	c["email_verified"] = true
	c["realm_access"] = map[string]any{"roles": []any{"farmer", "offline_access"}}
	return c
}

func newVerifier(t *testing.T) *Verifier {
	t.Helper()
	a, _ := testKeys(t)
	keys := NewStaticKeySet(map[string]*rsa.PublicKey{"kid-a": &a.PublicKey})
	v, err := NewVerifier(Config{Issuer: testIssuer, Audience: testAudience}, keys, clock.NewFake(testNow))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func tokenWith(t *testing.T, mutate func(c map[string]any)) string {
	t.Helper()
	a, _ := testKeys(t)
	c := validClaims()
	if mutate != nil {
		mutate(c)
	}
	return signToken(t, a, validHeader(), c)
}

func TestVerifyValidToken(t *testing.T) {
	v := newVerifier(t)
	got, err := v.Verify(context.Background(), tokenWith(t, nil))
	if err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
	if got.Subject != "user-1" || got.Issuer != testIssuer || got.Email != "farmer@example.org" || !got.EmailVerified {
		t.Fatalf("unexpected claims: %+v", got)
	}
	if len(got.Audience) != 1 || got.Audience[0] != testAudience {
		t.Fatalf("unexpected audience: %v", got.Audience)
	}
	if len(got.RealmRoles) != 2 || got.RealmRoles[0] != "farmer" {
		t.Fatalf("unexpected roles: %v", got.RealmRoles)
	}
	if !got.ExpiresAt.Equal(testNow.Add(5 * time.Minute)) {
		t.Fatalf("unexpected expiry: %v", got.ExpiresAt)
	}
}

func TestVerifyAudienceArray(t *testing.T) {
	v := newVerifier(t)
	tok := tokenWith(t, func(c map[string]any) { c["aud"] = []any{"account", testAudience} })
	if _, err := v.Verify(context.Background(), tok); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestVerifyRejectsBadClaims(t *testing.T) {
	v := newVerifier(t)
	future := func(d time.Duration) float64 { return float64(testNow.Add(d).Unix()) }

	tests := []struct {
		name   string
		mutate func(c map[string]any)
		code   string
	}{
		{"expired beyond leeway", func(c map[string]any) { c["exp"] = future(-time.Minute) }, "token_expired"},
		{"exp missing", func(c map[string]any) { delete(c, "exp") }, "token_invalid"},
		{"exp is a string", func(c map[string]any) { c["exp"] = "123" }, "token_invalid"},
		{"exp absurdly large", func(c map[string]any) { c["exp"] = 1e30 }, "token_invalid"},
		{"not valid yet", func(c map[string]any) { c["nbf"] = future(5 * time.Minute) }, "token_invalid"},
		{"issued in the future", func(c map[string]any) { c["iat"] = future(5 * time.Minute) }, "token_invalid"},
		{"wrong issuer", func(c map[string]any) { c["iss"] = "https://evil.example.org" }, "token_invalid"},
		{"wrong audience", func(c map[string]any) { c["aud"] = "someone-else" }, "token_invalid"},
		{"audience list without ours", func(c map[string]any) { c["aud"] = []any{"a", "b"} }, "token_invalid"},
		{"audience missing", func(c map[string]any) { delete(c, "aud") }, "token_invalid"},
		{"subject missing", func(c map[string]any) { delete(c, "sub") }, "token_invalid"},
		{"subject empty", func(c map[string]any) { c["sub"] = "" }, "token_invalid"},
	}
	for _, tt := range tests {
		_, err := v.Verify(context.Background(), tokenWith(t, tt.mutate))
		if apperr.KindOf(err) != apperr.KindUnauthenticated || apperr.CodeOf(err) != tt.code {
			t.Errorf("%s: kind=%v code=%q err=%v; want unauthenticated/%s",
				tt.name, apperr.KindOf(err), apperr.CodeOf(err), err, tt.code)
		}
	}
}

func TestVerifyLeewayAccepted(t *testing.T) {
	v := newVerifier(t)
	tok := tokenWith(t, func(c map[string]any) {
		c["exp"] = float64(testNow.Add(-10 * time.Second).Unix())
		c["nbf"] = float64(testNow.Add(10 * time.Second).Unix())
		c["iat"] = float64(testNow.Add(10 * time.Second).Unix())
	})
	if _, err := v.Verify(context.Background(), tok); err != nil {
		t.Fatalf("Verify() within leeway error = %v", err)
	}
}

func TestVerifyRejectsAlgorithmTricks(t *testing.T) {
	v := newVerifier(t)
	a, _ := testKeys(t)

	for _, alg := range []string{"none", "HS256", "HS512", "RS512", "ES256", ""} {
		h := validHeader()
		h["alg"] = alg
		tok := signToken(t, a, h, validClaims())
		if _, err := v.Verify(context.Background(), tok); apperr.CodeOf(err) != "token_invalid" {
			t.Errorf("alg %q: err = %v, want token_invalid", alg, err)
		}
	}

	unsigned := b64(mustJSON(t, map[string]any{"alg": "none", "kid": "kid-a"})) + "." +
		b64(mustJSON(t, validClaims())) + "."
	if _, err := v.Verify(context.Background(), unsigned); apperr.CodeOf(err) != "token_invalid" {
		t.Errorf("unsigned token: err = %v, want token_invalid", err)
	}
}

func TestVerifyRejectsHeaderProblems(t *testing.T) {
	v := newVerifier(t)
	a, _ := testKeys(t)

	noKid := validHeader()
	delete(noKid, "kid")
	crit := validHeader()
	crit["crit"] = []any{"exp"}
	longKid := validHeader()
	longKid["kid"] = strings.Repeat("k", maxKidLength+1)
	unknownKid := validHeader()
	unknownKid["kid"] = "kid-zzz"

	for name, h := range map[string]map[string]any{
		"missing kid": noKid,
		"crit header": crit,
		"long kid":    longKid,
		"unknown kid": unknownKid,
	} {
		tok := signToken(t, a, h, validClaims())
		if _, err := v.Verify(context.Background(), tok); apperr.CodeOf(err) != "token_invalid" {
			t.Errorf("%s: err = %v, want token_invalid", name, err)
		}
	}
}

func TestVerifyRejectsBadSignatures(t *testing.T) {
	v := newVerifier(t)
	a, b := testKeys(t)

	wrongKey := signToken(t, b, validHeader(), validClaims())
	if _, err := v.Verify(context.Background(), wrongKey); apperr.CodeOf(err) != "token_invalid" {
		t.Errorf("wrong signing key: err = %v, want token_invalid", err)
	}

	good := signToken(t, a, validHeader(), validClaims())
	parts := strings.Split(good, ".")
	forged := validClaims()
	forged["sub"] = "admin"
	tampered := parts[0] + "." + b64(mustJSON(t, forged)) + "." + parts[2]
	if _, err := v.Verify(context.Background(), tampered); apperr.CodeOf(err) != "token_invalid" {
		t.Errorf("tampered payload: err = %v, want token_invalid", err)
	}
}

func TestVerifyRejectsMalformedTokens(t *testing.T) {
	v := newVerifier(t)
	for name, tok := range map[string]string{
		"empty":         "",
		"two parts":     "a.b",
		"four parts":    "a.b.c.d",
		"empty parts":   "..",
		"bad base64":    "!!!.!!!.!!!",
		"not json":      b64([]byte("nope")) + "." + b64([]byte("nope")) + "." + b64([]byte("sig")),
		"oversize":      strings.Repeat("a", maxTokenBytes+1),
		"padded base64": "eyJhbGciOiJSUzI1NiJ9=.e30=.c2ln",
	} {
		_, err := v.Verify(context.Background(), tok)
		if apperr.KindOf(err) != apperr.KindUnauthenticated || apperr.CodeOf(err) != "token_invalid" {
			t.Errorf("%s: kind=%v code=%q", name, apperr.KindOf(err), apperr.CodeOf(err))
		}
	}
}

func TestVerifyErrorMessageDoesNotLeakReason(t *testing.T) {
	v := newVerifier(t)
	_, err := v.Verify(context.Background(), tokenWith(t, func(c map[string]any) { c["iss"] = "https://evil" }))
	if got := apperr.MessageOf(err); got != "invalid token" {
		t.Fatalf("message = %q, want generic message", got)
	}
	if !strings.Contains(err.Error(), "issuer mismatch") {
		t.Fatalf("log text should keep the reason, got %q", err.Error())
	}
}

type failingKeys struct {
	err error
}

func (f failingKeys) Key(context.Context, string) (*rsa.PublicKey, error) { return nil, f.err }

func TestVerifyPropagatesKeySetUnavailable(t *testing.T) {
	down := apperr.New(apperr.KindUnavailable, "jwks_down", "identity provider unreachable")
	v, err := NewVerifier(Config{Issuer: testIssuer, Audience: testAudience}, failingKeys{err: down}, clock.NewFake(testNow))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := testKeys(t)
	tok := signToken(t, a, validHeader(), validClaims())

	_, err = v.Verify(context.Background(), tok)
	if apperr.KindOf(err) != apperr.KindUnavailable {
		t.Fatalf("kind = %v, want unavailable (err=%v)", apperr.KindOf(err), err)
	}
}

func TestNewVerifierValidation(t *testing.T) {
	keys := NewStaticKeySet(nil)
	tests := []struct {
		name string
		cfg  Config
		keys KeySet
	}{
		{"nil keys", Config{Issuer: testIssuer, Audience: testAudience}, nil},
		{"empty issuer", Config{Audience: testAudience}, keys},
		{"empty audience", Config{Issuer: testIssuer}, keys},
		{"negative leeway", Config{Issuer: testIssuer, Audience: testAudience, Leeway: -time.Second}, keys},
		{"excessive leeway", Config{Issuer: testIssuer, Audience: testAudience, Leeway: time.Hour}, keys},
	}
	for _, tt := range tests {
		if _, err := NewVerifier(tt.cfg, tt.keys, nil); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid", tt.name, err)
		}
	}
}
