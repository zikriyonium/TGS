// Package identity verifies access tokens issued by the identity provider
// (Keycloak-compatible OIDC) and exposes the verified claims.
//
// Only RS256 is accepted. Tokens with any other algorithm (including "none"
// and HMAC variants) are rejected, which rules out algorithm-confusion
// attacks. Failure reasons are kept in the error cause for logs and are never
// part of the caller-facing message.
package identity

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

const maxTokenBytes = 16 * 1024

const minRSAKeyBits = 2048

const defaultLeeway = 30 * time.Second

const maxLeeway = 2 * time.Minute

const maxNumericDate = 253402300799

const maxKidLength = 256

// Config configures a Verifier.
type Config struct {
	// Issuer is the exact expected "iss" value, for example
	// https://auth.example.org/realms/tgs.
	Issuer string

	// Audience is the value that must appear in the token "aud" claim.
	Audience string

	// Leeway tolerates clock skew between this server and the identity
	// provider. Zero selects 30 seconds. The maximum is 2 minutes.
	Leeway time.Duration
}

// Claims are the verified claims this platform uses.
type Claims struct {
	Subject       string
	Issuer        string
	Audience      []string
	ExpiresAt     time.Time
	NotBefore     time.Time
	IssuedAt      time.Time
	Email         string
	EmailVerified bool
	RealmRoles    []string
}

// Verifier validates compact JWTs.
type Verifier struct {
	cfg  Config
	keys KeySet
	clk  clock.Clock
}

// NewVerifier creates a Verifier. A nil clk uses the system clock.
func NewVerifier(cfg Config, keys KeySet, clk clock.Clock) (*Verifier, error) {
	if keys == nil {
		return nil, apperr.New(apperr.KindInvalid, "identity_config_invalid", "key set must not be nil")
	}
	if strings.TrimSpace(cfg.Issuer) == "" {
		return nil, apperr.New(apperr.KindInvalid, "identity_config_invalid", "issuer must not be empty")
	}
	if strings.TrimSpace(cfg.Audience) == "" {
		return nil, apperr.New(apperr.KindInvalid, "identity_config_invalid", "audience must not be empty")
	}
	if cfg.Leeway < 0 || cfg.Leeway > maxLeeway {
		return nil, apperr.New(apperr.KindInvalid, "identity_config_invalid", "leeway must be between 0 and 2m")
	}
	if cfg.Leeway == 0 {
		cfg.Leeway = defaultLeeway
	}
	if clk == nil {
		clk = clock.System{}
	}
	return &Verifier{cfg: cfg, keys: keys, clk: clk}, nil
}

// Verify checks the token signature and claims and returns the claims.
//
// Failures are returned as apperr.KindUnauthenticated with code
// "token_invalid", or "token_expired" for an expired token. If the key set
// is temporarily unavailable the underlying unavailable/timeout error is
// returned so the caller can answer 503 instead of 401.
func (v *Verifier) Verify(ctx context.Context, token string) (Claims, error) {
	if token == "" || len(token) > maxTokenBytes {
		return Claims{}, invalid("token size out of range", nil)
	}

	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return Claims{}, invalid("token is not a compact JWS", nil)
	}

	header, err := decodeObject(parts[0])
	if err != nil {
		return Claims{}, invalid("header is malformed", err)
	}
	if alg, _ := header["alg"].(string); alg != "RS256" {
		return Claims{}, invalid("unsupported algorithm", nil)
	}
	if _, hasCrit := header["crit"]; hasCrit {
		return Claims{}, invalid("critical header parameters are not supported", nil)
	}
	kid, _ := header["kid"].(string)
	if kid == "" || len(kid) > maxKidLength {
		return Claims{}, invalid("key id missing or too long", nil)
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Claims{}, invalid("signature is malformed", err)
	}

	pub, err := v.keys.Key(ctx, kid)
	if err != nil {
		switch apperr.KindOf(err) {
		case apperr.KindUnavailable, apperr.KindTimeout, apperr.KindCanceled:
			return Claims{}, err
		}
		return Claims{}, invalid("signing key lookup failed", err)
	}
	if pub == nil || pub.N == nil || pub.N.BitLen() < minRSAKeyBits {
		return Claims{}, invalid("signing key is too weak", nil)
	}

	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig); err != nil {
		return Claims{}, invalid("signature mismatch", err)
	}

	payload, err := decodeObject(parts[1])
	if err != nil {
		return Claims{}, invalid("payload is malformed", err)
	}
	return v.validateClaims(payload)
}

func (v *Verifier) validateClaims(m map[string]any) (Claims, error) {
	now := v.clk.Now()

	exp, present, ok := numericDate(m, "exp")
	if !ok || !present {
		return Claims{}, invalid("exp missing or malformed", nil)
	}
	nbf, nbfPresent, ok := numericDate(m, "nbf")
	if !ok {
		return Claims{}, invalid("nbf malformed", nil)
	}
	iat, iatPresent, ok := numericDate(m, "iat")
	if !ok {
		return Claims{}, invalid("iat malformed", nil)
	}

	if !now.Before(exp.Add(v.cfg.Leeway)) {
		return Claims{}, apperr.New(apperr.KindUnauthenticated, "token_expired", "token expired")
	}
	if nbfPresent && now.Add(v.cfg.Leeway).Before(nbf) {
		return Claims{}, invalid("token is not valid yet", nil)
	}
	if iatPresent && iat.After(now.Add(v.cfg.Leeway)) {
		return Claims{}, invalid("token was issued in the future", nil)
	}

	issuer, _ := m["iss"].(string)
	if issuer != v.cfg.Issuer {
		return Claims{}, invalid("issuer mismatch", nil)
	}
	audience := audienceOf(m["aud"])
	if !containsString(audience, v.cfg.Audience) {
		return Claims{}, invalid("audience mismatch", nil)
	}
	subject, _ := m["sub"].(string)
	if subject == "" {
		return Claims{}, invalid("subject missing", nil)
	}

	email, _ := m["email"].(string)
	verified, _ := m["email_verified"].(bool)

	return Claims{
		Subject:       subject,
		Issuer:        issuer,
		Audience:      audience,
		ExpiresAt:     exp,
		NotBefore:     nbf,
		IssuedAt:      iat,
		Email:         email,
		EmailVerified: verified,
		RealmRoles:    realmRoles(m),
	}, nil
}

func invalid(reason string, cause error) error {
	if cause == nil {
		cause = errors.New(reason)
	} else {
		cause = fmt.Errorf("%s: %w", reason, cause)
	}
	return apperr.Wrap(apperr.KindUnauthenticated, "token_invalid", "invalid token", cause)
}

func decodeObject(segment string) (map[string]any, error) {
	raw, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errors.New("not a JSON object")
	}
	return m, nil
}

// numericDate reads a NumericDate claim. present is false when the claim is
// absent; ok is false when it is present but not a valid NumericDate.
func numericDate(m map[string]any, key string) (t time.Time, present, ok bool) {
	raw, exists := m[key]
	if !exists {
		return time.Time{}, false, true
	}
	f, isNumber := raw.(float64)
	if !isNumber || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > maxNumericDate {
		return time.Time{}, true, false
	}
	return time.Unix(int64(f), 0).UTC(), true, true
}

func audienceOf(v any) []string {
	switch a := v.(type) {
	case string:
		return []string{a}
	case []any:
		out := make([]string, 0, len(a))
		for _, item := range a {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func realmRoles(m map[string]any) []string {
	access, _ := m["realm_access"].(map[string]any)
	list, _ := access["roles"].([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
