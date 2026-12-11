// Package fcm sends push notifications through the Firebase Cloud Messaging
// HTTP v1 API. It signs in with a service-account key (OAuth 2.0 JWT bearer
// grant) and needs no other dependency.
package fcm

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/push"
)

const scope = "https://www.googleapis.com/auth/firebase.messaging"

const defaultEndpoint = "https://fcm.googleapis.com"

const defaultTokenURI = "https://oauth2.googleapis.com/token"

const maxResponseBytes = 1 << 20

// maxPayloadBytes stays below the 4096 bytes FCM allows, which leaves room
// for what FCM adds itself.
const maxPayloadBytes = 4000

const maxTTL = 28 * 24 * time.Hour

var projectPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{2,100}$`)

// HTTPClient is the subset of *http.Client the client uses.
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// Config configures a Client.
type Config struct {
	// CredentialsJSON is the content of the Firebase service-account key file.
	// Required. It is never logged or returned in an error.
	CredentialsJSON []byte

	// Endpoint is the address of FCM. Empty selects https://fcm.googleapis.com.
	Endpoint string

	// AllowInsecureHTTP permits http:// addresses. Tests only.
	AllowInsecureHTTP bool

	// Client performs the requests. Nil selects a client that never follows
	// redirects.
	Client HTTPClient

	// Timeout bounds one request. Zero selects 10 seconds.
	Timeout time.Duration
}

type credentials struct {
	Type        string `json:"type"`
	ProjectID   string `json:"project_id"`
	PrivateKey  string `json:"private_key"`
	ClientEmail string `json:"client_email"`
	TokenURI    string `json:"token_uri"`
}

// Client sends messages through FCM.
type Client struct {
	cfg      Config
	creds    credentials
	key      *rsa.PrivateKey
	base     *url.URL
	tokenURL *url.URL
	clk      clock.Clock

	mu      sync.Mutex
	token   string
	expires time.Time
}

var _ push.Sender = (*Client)(nil)

func invalidCredentials(msg string) error {
	return apperr.New(apperr.KindInvalid, "fcm_credentials_invalid", msg)
}

func parseURL(raw string, insecure bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.Host == "" {
		return nil, apperr.New(apperr.KindInvalid, "fcm_config_invalid", "an address is not a valid absolute URL")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && insecure) {
		return nil, apperr.New(apperr.KindInvalid, "fcm_config_invalid", "addresses must use https")
	}
	return u, nil
}

func parseKey(pemText string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, invalidCredentials("the private key is not PEM encoded")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, invalidCredentials("the private key cannot be read")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, invalidCredentials("the private key is not an RSA key")
	}
	return key, nil
}

// New creates a Client. A nil clk uses the system clock.
func New(cfg Config, clk clock.Clock) (*Client, error) {
	var creds credentials
	if err := json.Unmarshal(cfg.CredentialsJSON, &creds); err != nil {
		return nil, invalidCredentials("the credentials are not valid JSON")
	}
	if creds.Type != "service_account" {
		return nil, invalidCredentials("the credentials must be a service-account key")
	}
	if !projectPattern.MatchString(creds.ProjectID) || creds.ClientEmail == "" {
		return nil, invalidCredentials("the credentials need a project ID and a client e-mail address")
	}
	key, err := parseKey(creds.PrivateKey)
	if err != nil {
		return nil, err
	}

	if creds.TokenURI == "" {
		creds.TokenURI = defaultTokenURI
	}
	tokenURL, err := parseURL(creds.TokenURI, cfg.AllowInsecureHTTP)
	if err != nil {
		return nil, err
	}
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = defaultEndpoint
	}
	base, err := parseURL(endpoint, cfg.AllowInsecureHTTP)
	if err != nil {
		return nil, err
	}

	if cfg.Timeout < 0 {
		return nil, apperr.New(apperr.KindInvalid, "fcm_config_invalid", "the timeout must not be negative")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{
			Timeout:       cfg.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	if clk == nil {
		clk = clock.System{}
	}
	cfg.CredentialsJSON = nil
	return &Client{cfg: cfg, creds: creds, key: key, base: base, tokenURL: tokenURL, clk: clk}, nil
}

func b64(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

// assertion builds the signed JWT that is exchanged for an access token.
func (c *Client) assertion(now time.Time) (string, error) {
	header := []byte(`{"alg":"RS256","typ":"JWT"}`)
	claims, err := json.Marshal(map[string]any{
		"iss":   c.creds.ClientEmail,
		"scope": scope,
		"aud":   c.creds.TokenURI,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	})
	if err != nil {
		return "", apperr.Wrap(apperr.KindInternal, "fcm_sign_failed", "could not build the sign-in request", err)
	}
	signing := b64(header) + "." + b64(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", apperr.New(apperr.KindInternal, "fcm_sign_failed", "could not sign the sign-in request")
	}
	return signing + "." + b64(sig), nil
}

func unavailable(err error) error {
	return apperr.Wrap(apperr.KindUnavailable, "push_unavailable", "the push service is unreachable", err)
}

// accessToken returns an OAuth access token, fetching a new one when the
// cached one is about to expire or force is set.
func (c *Client) accessToken(ctx context.Context, force bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.clk.Now()
	if !force && c.token != "" && now.Before(c.expires) {
		return c.token, nil
	}

	assertion, err := c.assertion(now)
	if err != nil {
		return "", err
	}
	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", assertion)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", apperr.Wrap(apperr.KindInternal, "push_request_invalid", "could not build the sign-in request", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := c.cfg.Client.Do(req)
	if err != nil {
		return "", unavailable(err)
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	_ = resp.Body.Close()
	if readErr != nil {
		return "", unavailable(readErr)
	}

	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
		return "", apperr.New(apperr.KindUnavailable, "push_unavailable", "the push service is unavailable")
	default:
		return "", apperr.New(apperr.KindInternal, "push_credentials_invalid", "the push service refused the service account")
	}

	var tr struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(data, &tr); err != nil || tr.AccessToken == "" {
		return "", apperr.New(apperr.KindInternal, "push_unexpected_response", "the push service returned an unusable token")
	}
	lifetime := time.Duration(tr.ExpiresIn)*time.Second - time.Minute
	if lifetime < 10*time.Second {
		lifetime = 10 * time.Second
	}
	c.token = tr.AccessToken
	c.expires = now.Add(lifetime)
	return c.token, nil
}

func validData(key string) bool {
	lower := strings.ToLower(key)
	return key != "" && len(key) <= 64 && lower != "from" && !strings.HasPrefix(lower, "google") && !strings.HasPrefix(lower, "gcm")
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// buildPayload checks a message and encodes it. A message that fails the checks
// would be refused by FCM, so it is refused here without a request.
func buildPayload(m push.Message) ([]byte, error) {
	switch {
	case m.Token == "" || len(m.Token) > 4096 || strings.ContainsAny(m.Token, " \t\r\n") || hasControl(m.Token):
		return nil, push.Rejected("the push token is not valid")
	case utf8.RuneCountInString(m.Title) < 1 || utf8.RuneCountInString(m.Title) > 200 || !utf8.ValidString(m.Title):
		return nil, push.Rejected("the title must be 1 to 200 characters")
	case utf8.RuneCountInString(m.Body) < 1 || utf8.RuneCountInString(m.Body) > 1000 || !utf8.ValidString(m.Body):
		return nil, push.Rejected("the body must be 1 to 1000 characters")
	case m.TTL < 0 || m.TTL > maxTTL:
		return nil, push.Rejected("the time to live must be at most 4 weeks")
	}
	for k, v := range m.Data {
		if !validData(k) || len(v) > 1000 || !utf8.ValidString(v) {
			return nil, push.Rejected("a data entry is not valid")
		}
	}

	message := map[string]any{
		"token":        m.Token,
		"notification": map[string]string{"title": m.Title, "body": m.Body},
	}
	if len(m.Data) > 0 {
		message["data"] = m.Data
	}
	android := map[string]any{"priority": "HIGH"}
	if m.TTL > 0 {
		android["ttl"] = fmt.Sprintf("%ds", int64(m.TTL/time.Second))
	}
	message["android"] = android

	raw, err := json.Marshal(map[string]any{"message": message})
	if err != nil {
		return nil, push.Rejected("the message cannot be encoded")
	}
	if len(raw) > maxPayloadBytes {
		return nil, push.Rejected("the message is too large")
	}
	return raw, nil
}

type errorBody struct {
	Error struct {
		Message string `json:"message"`
		Status  string `json:"status"`
		Details []struct {
			ErrorCode string `json:"errorCode"`
		} `json:"details"`
	} `json:"error"`
}

// classify turns an FCM answer into an error. 200 is success.
func classify(status int, body []byte) error {
	if status == http.StatusOK {
		return nil
	}

	var parsed errorBody
	_ = json.Unmarshal(body, &parsed)
	code := parsed.Error.Status
	for _, d := range parsed.Error.Details {
		if d.ErrorCode != "" {
			code = d.ErrorCode
		}
	}
	message := strings.ToLower(parsed.Error.Message)

	switch {
	case status == http.StatusNotFound || code == "UNREGISTERED":
		return push.TokenInvalid()
	case status == http.StatusBadRequest && strings.Contains(message, "registration token"):
		return push.TokenInvalid()
	case status == http.StatusBadRequest:
		return push.Rejected("the push service refused the message")
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return apperr.New(apperr.KindInternal, "push_credentials_invalid", "the push service refused the credentials")
	case status == http.StatusTooManyRequests:
		return apperr.New(apperr.KindUnavailable, "push_quota_exceeded", "the push sending limit was reached")
	case status >= 500:
		return apperr.New(apperr.KindUnavailable, "push_unavailable", "the push service is unavailable")
	default:
		return apperr.New(apperr.KindInternal, "push_unexpected_status", "the push service answered with an unexpected status")
	}
}

// Send sends a message to one device. If the access token is refused it gets a
// new one and tries once more.
func (c *Client) Send(ctx context.Context, m push.Message) error {
	payload, err := buildPayload(m)
	if err != nil {
		return err
	}
	endpoint := c.base.JoinPath("v1", "projects", c.creds.ProjectID, "messages:send").String()

	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx, attempt > 0)
		if err != nil {
			return err
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return apperr.Wrap(apperr.KindInternal, "push_request_invalid", "could not build the request", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")

		resp, err := c.cfg.Client.Do(req)
		if err != nil {
			return unavailable(err)
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			return unavailable(readErr)
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		return classify(resp.StatusCode, data)
	}
}
