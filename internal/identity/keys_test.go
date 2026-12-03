package identity

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"math/big"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

func jwk(kid, use, alg string, pub *rsa.PublicKey) map[string]any {
	k := map[string]any{}
	k["kty"] = "RSA"
	k["n"] = b64(pub.N.Bytes())
	k["e"] = b64(big.NewInt(int64(pub.E)).Bytes())
	if kid != "" {
		k["kid"] = kid
	}
	if use != "" {
		k["use"] = use
	}
	if alg != "" {
		k["alg"] = alg
	}
	return k
}

func jwks(t *testing.T, keys ...map[string]any) []byte {
	t.Helper()
	list := make([]any, 0, len(keys))
	for _, k := range keys {
		list = append(list, k)
	}
	return mustJSON(t, map[string]any{"keys": list})
}

func TestParseJWKSKeepsOnlySigningKeys(t *testing.T) {
	a, b := testKeys(t)
	ec := map[string]any{"kty": "EC", "kid": "kid-ec", "crv": "P-256"}

	doc := jwks(t,
		jwk("kid-a", "sig", "RS256", &a.PublicKey),
		jwk("kid-enc", "enc", "RSA-OAEP", &b.PublicKey),
		jwk("kid-rs512", "sig", "RS512", &b.PublicKey),
		jwk("", "sig", "RS256", &b.PublicKey),
		ec,
	)

	got, err := ParseJWKS(doc)
	if err != nil {
		t.Fatalf("ParseJWKS() error = %v", err)
	}
	if len(got) != 1 || got["kid-a"] == nil {
		t.Fatalf("expected only kid-a, got %v", got)
	}
	if got["kid-a"].N.Cmp(a.PublicKey.N) != 0 || got["kid-a"].E != a.PublicKey.E {
		t.Fatal("parsed key does not match the original")
	}
}

func TestParseJWKSDefaultsWhenUseAndAlgAreAbsent(t *testing.T) {
	a, _ := testKeys(t)
	got, err := ParseJWKS(jwks(t, jwk("kid-a", "", "", &a.PublicKey)))
	if err != nil || got["kid-a"] == nil {
		t.Fatalf("ParseJWKS() = %v, %v", got, err)
	}
}

func TestParseJWKSErrors(t *testing.T) {
	a, _ := testKeys(t)
	weak, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		data []byte
		code string
	}{
		{"empty", nil, "jwks_invalid"},
		{"not json", []byte("nope"), "jwks_invalid"},
		{"no keys", []byte(`{"keys":[]}`), "jwks_no_usable_keys"},
		{"only weak key", jwks(t, jwk("weak", "sig", "RS256", &weak.PublicKey)), "jwks_no_usable_keys"},
		{"duplicate kid", jwks(t, jwk("dup", "sig", "RS256", &a.PublicKey), jwk("dup", "sig", "RS256", &a.PublicKey)), "jwks_invalid"},
	}
	for _, tt := range tests {
		_, err := ParseJWKS(tt.data)
		if apperr.KindOf(err) != apperr.KindInvalid || apperr.CodeOf(err) != tt.code {
			t.Errorf("%s: kind=%v code=%q err=%v; want invalid/%s",
				tt.name, apperr.KindOf(err), apperr.CodeOf(err), err, tt.code)
		}
	}
}

func TestVerifierWorksWithParsedJWKS(t *testing.T) {
	a, _ := testKeys(t)
	keys, err := ParseJWKS(jwks(t, jwk("kid-a", "sig", "RS256", &a.PublicKey)))
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVerifier(Config{Issuer: testIssuer, Audience: testAudience}, NewStaticKeySet(keys), clock.NewFake(testNow))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(context.Background(), signToken(t, a, validHeader(), validClaims())); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestStaticKeySetUnknownKey(t *testing.T) {
	_, err := NewStaticKeySet(nil).Key(context.Background(), "missing")
	if apperr.KindOf(err) != apperr.KindUnauthenticated {
		t.Fatalf("kind = %v, want unauthenticated", apperr.KindOf(err))
	}
}
