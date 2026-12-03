package identity

import (
	"context"
	"crypto/rsa"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

const defaultKeyTTL = 10 * time.Minute

const defaultMinRefreshGap = 30 * time.Second

const defaultMaxStale = time.Hour

const defaultFetchTimeout = 5 * time.Second

// HTTPClient is the subset of *http.Client used to fetch the key set.
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// RemoteConfig configures a RemoteKeySet.
type RemoteConfig struct {
	// URL is the JWKS endpoint, for example
	// https://auth.example.org/realms/tgs/protocol/openid-connect/certs.
	URL string

	// AllowInsecureHTTP permits a plain http:// URL. Use it only for local
	// development and tests.
	AllowInsecureHTTP bool

	// Client performs the request. Nil selects a client that never follows
	// redirects.
	Client HTTPClient

	// TTL is how long fetched keys are used before they are refreshed.
	// Zero selects 10 minutes.
	TTL time.Duration

	// MinRefreshGap is the minimum time between two fetch attempts. It
	// bounds the load an attacker can cause with tokens that carry unknown
	// key IDs. Zero selects 30 seconds.
	MinRefreshGap time.Duration

	// MaxStale is how long cached keys may keep being used while the
	// identity provider is unreachable. Zero selects 1 hour.
	MaxStale time.Duration

	// FetchTimeout bounds a single fetch. Zero selects 5 seconds.
	FetchTimeout time.Duration
}

type keySnapshot struct {
	keys        map[string]*rsa.PublicKey
	fetchedAt   time.Time
	lastAttempt time.Time
	lastErr     error
}

// RemoteKeySet is a KeySet that loads signing keys from a JWKS endpoint.
//
// Behaviour:
//   - Keys are cached for TTL and refreshed lazily on use.
//   - A token with an unknown key ID triggers at most one refresh per
//     MinRefreshGap, which both picks up key rotation and limits abuse.
//   - Concurrent callers share one fetch.
//   - If the endpoint fails, cached keys are still served for up to MaxStale.
//     With no usable cache the error is apperr.KindUnavailable.
type RemoteKeySet struct {
	cfg RemoteConfig
	clk clock.Clock

	fetchMu sync.Mutex

	mu   sync.RWMutex
	snap keySnapshot
}

var _ KeySet = (*RemoteKeySet)(nil)

// NewRemoteKeySet creates a RemoteKeySet. A nil clk uses the system clock.
func NewRemoteKeySet(cfg RemoteConfig, clk clock.Clock) (*RemoteKeySet, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Host == "" {
		return nil, apperr.New(apperr.KindInvalid, "identity_config_invalid", "JWKS URL is not a valid absolute URL")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && cfg.AllowInsecureHTTP:
	default:
		return nil, apperr.New(apperr.KindInvalid, "identity_config_invalid", "JWKS URL must use https")
	}

	if cfg.TTL < 0 || cfg.MinRefreshGap < 0 || cfg.MaxStale < 0 || cfg.FetchTimeout < 0 {
		return nil, apperr.New(apperr.KindInvalid, "identity_config_invalid", "JWKS durations must not be negative")
	}
	if cfg.TTL == 0 {
		cfg.TTL = defaultKeyTTL
	}
	if cfg.MinRefreshGap == 0 {
		cfg.MinRefreshGap = defaultMinRefreshGap
	}
	if cfg.MaxStale == 0 {
		cfg.MaxStale = defaultMaxStale
	}
	if cfg.FetchTimeout == 0 {
		cfg.FetchTimeout = defaultFetchTimeout
	}
	if cfg.MinRefreshGap > cfg.TTL {
		return nil, apperr.New(apperr.KindInvalid, "identity_config_invalid", "JWKS min refresh gap must not exceed the TTL")
	}
	if cfg.MaxStale < cfg.TTL {
		return nil, apperr.New(apperr.KindInvalid, "identity_config_invalid", "JWKS max stale must not be below the TTL")
	}

	if cfg.Client == nil {
		cfg.Client = &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	if clk == nil {
		clk = clock.System{}
	}
	return &RemoteKeySet{cfg: cfg, clk: clk}, nil
}

// Key returns the signing key for kid.
func (r *RemoteKeySet) Key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	now := r.clk.Now()
	snap := r.snapshot()

	if k, ok := snap.keys[kid]; ok && now.Sub(snap.fetchedAt) < r.cfg.TTL {
		return k, nil
	}

	if snap.lastAttempt.IsZero() || now.Sub(snap.lastAttempt) >= r.cfg.MinRefreshGap {
		if err := r.refresh(ctx); err != nil {
			if k, ok := snap.keys[kid]; ok && now.Sub(snap.fetchedAt) < r.cfg.MaxStale {
				return k, nil
			}
			return nil, err
		}
		if k, ok := r.snapshot().keys[kid]; ok {
			return k, nil
		}
		return nil, errKeyUnknown()
	}

	if k, ok := snap.keys[kid]; ok && now.Sub(snap.fetchedAt) < r.cfg.MaxStale {
		return k, nil
	}
	if len(snap.keys) == 0 {
		return nil, errNoKeys(snap.lastErr)
	}
	return nil, errKeyUnknown()
}

func (r *RemoteKeySet) snapshot() keySnapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.snap
}

// refresh fetches the key set unless another caller has just done so.
func (r *RemoteKeySet) refresh(ctx context.Context) error {
	r.fetchMu.Lock()
	defer r.fetchMu.Unlock()

	now := r.clk.Now()
	if s := r.snapshot(); !s.lastAttempt.IsZero() && now.Sub(s.lastAttempt) < r.cfg.MinRefreshGap {
		return s.lastErr
	}

	keys, err := r.fetch(ctx)
	if err != nil && ctx.Err() != nil {
		// The caller gave up; do not record a failed attempt that would
		// block other callers for MinRefreshGap.
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.snap.lastAttempt = now
	r.snap.lastErr = err
	if err == nil {
		r.snap.keys = keys
		r.snap.fetchedAt = now
	}
	return err
}

func (r *RemoteKeySet) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.FetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.cfg.URL, nil)
	if err != nil {
		return nil, apperr.Wrap(apperr.KindInternal, "jwks_request_invalid", "could not build the JWKS request", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := r.cfg.Client.Do(req)
	if err != nil {
		return nil, apperr.Wrap(apperr.KindUnavailable, "jwks_fetch_failed", "could not fetch signing keys", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, apperr.New(apperr.KindUnavailable, "jwks_fetch_failed", "signing key endpoint returned an unexpected status")
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKSBytes+1))
	if err != nil {
		return nil, apperr.Wrap(apperr.KindUnavailable, "jwks_fetch_failed", "could not read the signing key response", err)
	}
	keys, err := ParseJWKS(data)
	if err != nil {
		return nil, apperr.Wrap(apperr.KindUnavailable, "jwks_invalid_response", "signing key endpoint returned an unusable key set", err)
	}
	return keys, nil
}

func errKeyUnknown() error {
	return apperr.New(apperr.KindUnauthenticated, "key_unknown", "unknown signing key")
}

func errNoKeys(lastErr error) error {
	if lastErr != nil {
		return lastErr
	}
	return apperr.New(apperr.KindUnavailable, "jwks_unavailable", "signing keys are not available")
}
