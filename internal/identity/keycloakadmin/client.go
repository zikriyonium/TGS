// Package keycloakadmin is a small client of the Keycloak Admin REST API. It
// does only what sign-up needs: create, enable, delete and read an account.
//
// It signs in as a service account (client credentials). The account needs the
// realm-management roles manage-users and view-users.
package keycloakadmin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

const maxResponseBytes = 1 << 20

// Keycloak's default user profile requires a first and a last name. TANZIL
// does not collect names, so accounts created here carry these placeholders.
const placeholderFirstName = "TANZIL"

const placeholderLastName = "User"

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

var realmPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// HTTPClient is the subset of *http.Client the client uses.
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// Config configures a Client.
type Config struct {
	// BaseURL is the address of Keycloak without /realms, for example
	// https://auth.example.org.
	BaseURL string

	// Realm is the realm the accounts live in.
	Realm string

	// ClientID and ClientSecret identify the service account.
	ClientID string

	ClientSecret string

	// AllowInsecureHTTP permits a plain http:// BaseURL. Use it only for local
	// development and tests.
	AllowInsecureHTTP bool

	// Client performs the requests. Nil selects a client that never follows
	// redirects.
	Client HTTPClient

	// Timeout bounds one request. Zero selects 10 seconds.
	Timeout time.Duration
}

// Client talks to the Keycloak Admin API.
type Client struct {
	cfg  Config
	base *url.URL
	clk  clock.Clock

	mu      sync.Mutex
	token   string
	expires time.Time
}

// New creates a Client. A nil clk uses the system clock.
func New(cfg Config, clk clock.Clock) (*Client, error) {
	base, err := url.Parse(strings.TrimRight(cfg.BaseURL, "/"))
	if err != nil || base.Host == "" {
		return nil, apperr.New(apperr.KindInvalid, "idp_config_invalid", "the Keycloak address is not a valid absolute URL")
	}
	switch {
	case base.Scheme == "https":
	case base.Scheme == "http" && cfg.AllowInsecureHTTP:
	default:
		return nil, apperr.New(apperr.KindInvalid, "idp_config_invalid", "the Keycloak address must use https")
	}
	if !realmPattern.MatchString(cfg.Realm) || cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, apperr.New(apperr.KindInvalid, "idp_config_invalid", "the realm, client ID and client secret are required")
	}
	if cfg.Timeout < 0 {
		return nil, apperr.New(apperr.KindInvalid, "idp_config_invalid", "the timeout must not be negative")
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
	return &Client{cfg: cfg, base: base, clk: clk}, nil
}

func (c *Client) endpoint(parts ...string) *url.URL {
	return c.base.JoinPath(parts...)
}

func (c *Client) adminUsers(extra ...string) *url.URL {
	parts := append([]string{"admin", "realms", c.cfg.Realm, "users"}, extra...)
	return c.endpoint(parts...)
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

// accessToken returns a service-account token, fetching a new one when the
// cached one is about to expire or force is set.
func (c *Client) accessToken(ctx context.Context, force bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !force && c.token != "" && c.clk.Now().Before(c.expires) {
		return c.token, nil
	}

	form := url.Values{}
	form.Set("grant_type", "client_credentials")
	form.Set("client_id", c.cfg.ClientID)
	form.Set("client_secret", c.cfg.ClientSecret)

	u := c.endpoint("realms", c.cfg.Realm, "protocol", "openid-connect", "token")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", apperr.Wrap(apperr.KindInternal, "idp_request_invalid", "could not build the token request", err)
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
		return "", apperr.New(apperr.KindUnavailable, "idp_unavailable", "the identity provider is unavailable")
	default:
		return "", apperr.New(apperr.KindInternal, "idp_credentials_invalid", "the identity provider refused the service account")
	}

	var tr tokenResponse
	if err := json.Unmarshal(data, &tr); err != nil || tr.AccessToken == "" {
		return "", apperr.New(apperr.KindInternal, "idp_unexpected_response", "the identity provider returned an unusable token response")
	}
	lifetime := time.Duration(tr.ExpiresIn)*time.Second - 30*time.Second
	if lifetime < 5*time.Second {
		lifetime = 5 * time.Second
	}
	c.token = tr.AccessToken
	c.expires = c.clk.Now().Add(lifetime)
	return c.token, nil
}

// call sends an authenticated request. If the token is refused it fetches a
// new one and tries once more.
func (c *Client) call(ctx context.Context, method string, u *url.URL, body any) (int, http.Header, []byte, error) {
	var payload []byte
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, nil, apperr.Wrap(apperr.KindInternal, "idp_request_invalid", "could not encode the request", err)
		}
		payload = raw
	}

	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx, attempt > 0)
		if err != nil {
			return 0, nil, nil, err
		}

		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
		if err != nil {
			return 0, nil, nil, apperr.Wrap(apperr.KindInternal, "idp_request_invalid", "could not build the request", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.cfg.Client.Do(req)
		if err != nil {
			return 0, nil, nil, unavailable(err)
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			return 0, nil, nil, unavailable(readErr)
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		return resp.StatusCode, resp.Header, data, nil
	}
}

func unavailable(err error) error {
	return apperr.Wrap(apperr.KindUnavailable, "idp_unavailable", "the identity provider is unreachable", err)
}

func statusError(status int) error {
	switch {
	case status == http.StatusNotFound:
		return apperr.New(apperr.KindNotFound, "idp_user_not_found", "account not found")
	case status == http.StatusConflict:
		return apperr.New(apperr.KindConflict, "idp_user_exists", "an account with this e-mail address already exists")
	case status == http.StatusBadRequest:
		return apperr.New(apperr.KindInvalid, "idp_rejected", "the identity provider rejected the request")
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return apperr.New(apperr.KindInternal, "idp_credentials_invalid", "the service account is not allowed to manage users")
	case status >= 500 || status == http.StatusTooManyRequests:
		return apperr.New(apperr.KindUnavailable, "idp_unavailable", "the identity provider is unavailable")
	default:
		return apperr.New(apperr.KindInternal, "idp_unexpected_status", "the identity provider answered with an unexpected status")
	}
}

func invalidSubject() error {
	return apperr.New(apperr.KindInvalid, "idp_subject_invalid", "the account ID is not valid")
}

// CreateUser creates a disabled account that uses the e-mail address as its
// user name and returns its subject. The password is sent to Keycloak and is
// never logged or kept.
func (c *Client) CreateUser(ctx context.Context, email, password string) (string, error) {
	credential := map[string]any{"type": "password", "value": password, "temporary": false}
	body := make(map[string]any, 7)
	body["username"] = email
	body["email"] = email
	body["enabled"] = false
	body["emailVerified"] = false
	body["firstName"] = placeholderFirstName
	body["lastName"] = placeholderLastName
	body["credentials"] = []any{credential}

	status, header, _, err := c.call(ctx, http.MethodPost, c.adminUsers(), body)
	if err != nil {
		return "", err
	}
	if status != http.StatusCreated {
		return "", statusError(status)
	}

	if location := header.Get("Location"); location != "" {
		if id := path.Base(strings.TrimRight(location, "/")); uuidPattern.MatchString(id) {
			return id, nil
		}
	}
	return c.findByUsername(ctx, email)
}

func (c *Client) findByUsername(ctx context.Context, username string) (string, error) {
	u := c.adminUsers()
	q := u.Query()
	q.Set("username", username)
	q.Set("exact", "true")
	u.RawQuery = q.Encode()

	status, _, data, err := c.call(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", statusError(status)
	}

	var users []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(data, &users); err != nil || len(users) == 0 || !uuidPattern.MatchString(users[0].ID) {
		return "", apperr.New(apperr.KindInternal, "idp_unexpected_response", "the identity provider did not return the new account")
	}
	return users[0].ID, nil
}

// SetEnabled enables or disables an account.
func (c *Client) SetEnabled(ctx context.Context, subject string, enabled bool) error {
	if !uuidPattern.MatchString(subject) {
		return invalidSubject()
	}
	status, _, _, err := c.call(ctx, http.MethodPut, c.adminUsers(subject), map[string]any{"enabled": enabled})
	if err != nil {
		return err
	}
	if status != http.StatusNoContent && status != http.StatusOK {
		return statusError(status)
	}
	return nil
}

// DeleteUser deletes an account. An account that does not exist is not an
// error.
func (c *Client) DeleteUser(ctx context.Context, subject string) error {
	if !uuidPattern.MatchString(subject) {
		return invalidSubject()
	}
	status, _, _, err := c.call(ctx, http.MethodDelete, c.adminUsers(subject), nil)
	if err != nil {
		return err
	}
	switch status {
	case http.StatusNoContent, http.StatusOK, http.StatusNotFound:
		return nil
	}
	return statusError(status)
}

// Email returns the e-mail address of an account.
func (c *Client) Email(ctx context.Context, subject string) (string, error) {
	if !uuidPattern.MatchString(subject) {
		return "", invalidSubject()
	}
	status, _, data, err := c.call(ctx, http.MethodGet, c.adminUsers(subject), nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", statusError(status)
	}

	var user struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(data, &user); err != nil {
		return "", apperr.New(apperr.KindInternal, "idp_unexpected_response", "the identity provider returned an unusable account")
	}
	return user.Email, nil
}
