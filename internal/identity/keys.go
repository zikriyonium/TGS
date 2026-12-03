package identity

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const maxJWKSBytes = 1 << 20

// KeySet resolves a token signing key by its key ID.
//
// Implementations return an apperr.KindUnavailable error when the key source
// cannot be reached, so the verifier can distinguish "bad token" from
// "identity provider unreachable".
type KeySet interface {
	Key(ctx context.Context, kid string) (*rsa.PublicKey, error)
}

// StaticKeySet is an immutable in-memory KeySet.
type StaticKeySet struct {
	keys map[string]*rsa.PublicKey
}

var _ KeySet = (*StaticKeySet)(nil)

// NewStaticKeySet creates a KeySet from keys. The map is copied.
func NewStaticKeySet(keys map[string]*rsa.PublicKey) *StaticKeySet {
	cp := make(map[string]*rsa.PublicKey, len(keys))
	for kid, k := range keys {
		cp[kid] = k
	}
	return &StaticKeySet{keys: cp}
}

// Key returns the key for kid.
func (s *StaticKeySet) Key(_ context.Context, kid string) (*rsa.PublicKey, error) {
	k, ok := s.keys[kid]
	if !ok {
		return nil, apperr.New(apperr.KindUnauthenticated, "key_unknown", "unknown signing key")
	}
	return k, nil
}

// ParseJWKS extracts usable RS256 signing keys from a JWKS document.
//
// Keys that are not RSA, are marked for encryption, advertise another
// algorithm, have no key ID, or are shorter than 2048 bits are skipped; an
// identity provider such as Keycloak publishes several kinds of keys in the
// same document. Duplicate key IDs are rejected because they would make key
// selection ambiguous. An error is returned if no usable key remains.
func ParseJWKS(data []byte) (map[string]*rsa.PublicKey, error) {
	if len(data) == 0 || len(data) > maxJWKSBytes {
		return nil, apperr.New(apperr.KindInvalid, "jwks_invalid", "JWKS document size out of range")
	}

	var doc struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, apperr.Wrap(apperr.KindInvalid, "jwks_invalid", "JWKS document is not valid JSON", err)
	}

	out := make(map[string]*rsa.PublicKey)
	for _, k := range doc.Keys {
		kty, _ := k["kty"].(string)
		use, _ := k["use"].(string)
		alg, _ := k["alg"].(string)
		kid, _ := k["kid"].(string)
		if kty != "RSA" || kid == "" {
			continue
		}
		if use != "" && use != "sig" {
			continue
		}
		if alg != "" && alg != "RS256" {
			continue
		}

		pub, ok := rsaKey(k)
		if !ok {
			continue
		}
		if _, dup := out[kid]; dup {
			return nil, apperr.New(apperr.KindInvalid, "jwks_invalid", "JWKS contains duplicate key IDs")
		}
		out[kid] = pub
	}

	if len(out) == 0 {
		return nil, apperr.New(apperr.KindInvalid, "jwks_no_usable_keys", "JWKS contains no usable RS256 signing keys")
	}
	return out, nil
}

func rsaKey(k map[string]any) (*rsa.PublicKey, bool) {
	nStr, _ := k["n"].(string)
	eStr, _ := k["e"].(string)
	nBytes, err := base64.RawURLEncoding.DecodeString(nStr)
	if err != nil || len(nBytes) == 0 {
		return nil, false
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(eStr)
	if err != nil || len(eBytes) == 0 {
		return nil, false
	}

	n := new(big.Int).SetBytes(nBytes)
	e := new(big.Int).SetBytes(eBytes)
	if n.BitLen() < minRSAKeyBits || !e.IsInt64() || e.Int64() < 3 || e.Int64() > 1<<31-1 {
		return nil, false
	}
	return &rsa.PublicKey{N: n, E: int(e.Int64())}, true
}
