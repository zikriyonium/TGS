package keycloakadmin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

var bg = context.Background()

var testNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

const testSecret = "service-account-secret"

type fakeKeycloak struct {
	srv *httptest.Server

	mu         sync.Mutex
	tokenCalls int
	token      string
	nextID     int
	users      map[string]map[string]any
	noLocation bool
	lastBody   map[string]any
}

func newFakeKeycloak(t *testing.T) *fakeKeycloak {
	t.Helper()
	f := &fakeKeycloak{users: make(map[string]map[string]any)}
	mux := http.NewServeMux()

	mux.HandleFunc("POST /realms/tgs/protocol/openid-connect/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.Form.Get("grant_type") != "client_credentials" ||
			r.Form.Get("client_id") != "tgs-backend" || r.Form.Get("client_secret") != testSecret {
			http.Error(w, `{"error":"unauthorized_client"}`, http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.tokenCalls++
		f.token = fmt.Sprintf("token-%d", f.tokenCalls)
		token := f.token
		f.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"expires_in":300,"token_type":"Bearer"}`, token)
	})

	authorised := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			want := "Bearer " + f.token
			valid := f.token != "" && r.Header.Get("Authorization") == want
			f.mu.Unlock()
			if !valid {
				http.Error(w, `{"error":"HTTP 401 Unauthorized"}`, http.StatusUnauthorized)
				return
			}
			next(w, r)
		}
	}

	mux.HandleFunc("POST /admin/realms/tgs/users", authorised(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "{}", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.lastBody = body
		username, _ := body["username"].(string)
		for _, u := range f.users {
			if u["username"] == username {
				http.Error(w, `{"errorMessage":"User exists with same username"}`, http.StatusConflict)
				return
			}
		}
		f.nextID++
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", f.nextID)
		f.users[id] = body
		if !f.noLocation {
			w.Header().Set("Location", f.srv.URL+"/admin/realms/tgs/users/"+id)
		}
		w.WriteHeader(http.StatusCreated)
	}))

	mux.HandleFunc("GET /admin/realms/tgs/users", authorised(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var found []map[string]any
		for id, u := range f.users {
			if u["username"] == r.URL.Query().Get("username") {
				found = append(found, map[string]any{"id": id})
			}
		}
		_ = json.NewEncoder(w).Encode(found)
	}))

	mux.HandleFunc("GET /admin/realms/tgs/users/{id}", authorised(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		u, ok := f.users[r.PathValue("id")]
		if !ok {
			http.Error(w, "{}", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(u)
	}))

	mux.HandleFunc("PUT /admin/realms/tgs/users/{id}", authorised(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "{}", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		u, ok := f.users[r.PathValue("id")]
		if !ok {
			http.Error(w, "{}", http.StatusNotFound)
			return
		}
		for k, v := range body {
			u[k] = v
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	mux.HandleFunc("DELETE /admin/realms/tgs/users/{id}", authorised(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if _, ok := f.users[r.PathValue("id")]; !ok {
			http.Error(w, "{}", http.StatusNotFound)
			return
		}
		delete(f.users, r.PathValue("id"))
		w.WriteHeader(http.StatusNoContent)
	}))

	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeKeycloak) client(t *testing.T) *Client {
	t.Helper()
	c, err := New(Config{BaseURL: f.srv.URL, Realm: "tgs", ClientID: "tgs-backend", ClientSecret: testSecret, AllowInsecureHTTP: true}, clock.NewFake(testNow))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return c
}

func (f *fakeKeycloak) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokenCalls
}

func TestCreateEnableReadDelete(t *testing.T) {
	f := newFakeKeycloak(t)
	c := f.client(t)

	id, err := c.CreateUser(bg, "new@example.org", "super-secret-password")
	if err != nil || !uuidPattern.MatchString(id) {
		t.Fatalf("CreateUser() = %q, %v", id, err)
	}

	f.mu.Lock()
	body := f.lastBody
	f.mu.Unlock()
	if body["username"] != "new@example.org" || body["email"] != "new@example.org" || body["enabled"] != false || body["emailVerified"] != false {
		t.Fatalf("unexpected account data: %v", body)
	}
	if body["firstName"] != placeholderFirstName || body["lastName"] != placeholderLastName {
		t.Fatalf("placeholder names missing: %v", body)
	}
	credentials, _ := body["credentials"].([]any)
	first, _ := credentials[0].(map[string]any)
	if len(credentials) != 1 || first["type"] != "password" || first["value"] != "super-secret-password" || first["temporary"] != false {
		t.Fatalf("unexpected credentials: %v", credentials)
	}

	if email, err := c.Email(bg, id); err != nil || email != "new@example.org" {
		t.Fatalf("Email() = %q, %v", email, err)
	}

	if err := c.SetEnabled(bg, id, true); err != nil {
		t.Fatalf("SetEnabled() error = %v", err)
	}
	f.mu.Lock()
	enabled := f.users[id]["enabled"]
	f.mu.Unlock()
	if enabled != true {
		t.Fatalf("enabled = %v, want true", enabled)
	}

	if err := c.DeleteUser(bg, id); err != nil {
		t.Fatalf("DeleteUser() error = %v", err)
	}
	if _, err := c.Email(bg, id); apperr.CodeOf(err) != "idp_user_not_found" {
		t.Fatalf("Email() of a deleted account: %v", err)
	}
	if err := c.DeleteUser(bg, id); err != nil {
		t.Fatalf("deleting a missing account must not fail: %v", err)
	}
}

func TestTokenIsCachedAndRefreshedOnce(t *testing.T) {
	f := newFakeKeycloak(t)
	c := f.client(t)

	for i := 0; i < 3; i++ {
		if _, err := c.CreateUser(bg, fmt.Sprintf("user%d@example.org", i), "super-secret-password"); err != nil {
			t.Fatal(err)
		}
	}
	if f.calls() != 1 {
		t.Fatalf("token requests = %d, want 1 (the token must be cached)", f.calls())
	}

	f.mu.Lock()
	f.token = "revoked-on-the-server"
	f.mu.Unlock()
	if _, err := c.CreateUser(bg, "after-revocation@example.org", "super-secret-password"); err != nil {
		t.Fatalf("a refused token must be replaced and the call repeated: %v", err)
	}
	if f.calls() != 2 {
		t.Fatalf("token requests = %d, want 2", f.calls())
	}
}

func TestTokenExpiryAtTheClock(t *testing.T) {
	f := newFakeKeycloak(t)
	clk := clock.NewFake(testNow)
	c, err := New(Config{BaseURL: f.srv.URL, Realm: "tgs", ClientID: "tgs-backend", ClientSecret: testSecret, AllowInsecureHTTP: true}, clk)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.CreateUser(bg, "a@example.org", "super-secret-password"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(5 * time.Minute)
	if _, err := c.CreateUser(bg, "b@example.org", "super-secret-password"); err != nil {
		t.Fatal(err)
	}
	if f.calls() != 2 {
		t.Fatalf("token requests = %d, want 2 after the token expired", f.calls())
	}
}

func TestLocationHeaderIsOptional(t *testing.T) {
	f := newFakeKeycloak(t)
	f.noLocation = true
	c := f.client(t)

	id, err := c.CreateUser(bg, "nolocation@example.org", "super-secret-password")
	if err != nil || !uuidPattern.MatchString(id) {
		t.Fatalf("CreateUser() without a Location header = %q, %v; the account must be found by user name", id, err)
	}
}

func TestStatusMapping(t *testing.T) {
	f := newFakeKeycloak(t)
	c := f.client(t)

	if _, err := c.CreateUser(bg, "dup@example.org", "super-secret-password"); err != nil {
		t.Fatal(err)
	}
	_, err := c.CreateUser(bg, "dup@example.org", "super-secret-password")
	if apperr.CodeOf(err) != "idp_user_exists" || apperr.KindOf(err) != apperr.KindConflict {
		t.Fatalf("duplicate: kind=%v code=%q", apperr.KindOf(err), apperr.CodeOf(err))
	}

	missing := "00000000-0000-4000-8000-0000000000ff"
	if err := c.SetEnabled(bg, missing, true); apperr.CodeOf(err) != "idp_user_not_found" {
		t.Fatalf("SetEnabled of a missing account: %v", err)
	}
	if _, err := c.Email(bg, missing); apperr.CodeOf(err) != "idp_user_not_found" {
		t.Fatalf("Email of a missing account: %v", err)
	}

	for _, bad := range []string{"", "not-a-uuid", "../../master", "00000000-0000-4000-8000-0000000000ff/credentials"} {
		if err := c.SetEnabled(bg, bad, true); apperr.CodeOf(err) != "idp_subject_invalid" {
			t.Errorf("SetEnabled(%q) = %v, want idp_subject_invalid", bad, err)
		}
		if err := c.DeleteUser(bg, bad); apperr.CodeOf(err) != "idp_subject_invalid" {
			t.Errorf("DeleteUser(%q) = %v, want idp_subject_invalid", bad, err)
		}
		if _, err := c.Email(bg, bad); apperr.CodeOf(err) != "idp_subject_invalid" {
			t.Errorf("Email(%q) = %v, want idp_subject_invalid", bad, err)
		}
	}
}

func TestStatusError(t *testing.T) {
	tests := []struct {
		status int
		kind   apperr.Kind
		code   string
	}{
		{http.StatusNotFound, apperr.KindNotFound, "idp_user_not_found"},
		{http.StatusConflict, apperr.KindConflict, "idp_user_exists"},
		{http.StatusBadRequest, apperr.KindInvalid, "idp_rejected"},
		{http.StatusUnauthorized, apperr.KindInternal, "idp_credentials_invalid"},
		{http.StatusForbidden, apperr.KindInternal, "idp_credentials_invalid"},
		{http.StatusInternalServerError, apperr.KindUnavailable, "idp_unavailable"},
		{http.StatusBadGateway, apperr.KindUnavailable, "idp_unavailable"},
		{http.StatusTooManyRequests, apperr.KindUnavailable, "idp_unavailable"},
		{http.StatusTeapot, apperr.KindInternal, "idp_unexpected_status"},
		{http.StatusFound, apperr.KindInternal, "idp_unexpected_status"},
	}
	for _, tt := range tests {
		if err := statusError(tt.status); apperr.KindOf(err) != tt.kind || apperr.CodeOf(err) != tt.code {
			t.Errorf("statusError(%d) = %v/%q, want %v/%s", tt.status, apperr.KindOf(err), apperr.CodeOf(err), tt.kind, tt.code)
		}
	}
}

func TestBadServiceAccountCredentials(t *testing.T) {
	f := newFakeKeycloak(t)
	c, err := New(Config{BaseURL: f.srv.URL, Realm: "tgs", ClientID: "tgs-backend", ClientSecret: "wrong", AllowInsecureHTTP: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.CreateUser(bg, "a@example.org", "super-secret-password")
	if apperr.CodeOf(err) != "idp_credentials_invalid" {
		t.Fatalf("err = %v, want idp_credentials_invalid", err)
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Fatalf("the error leaks the client secret: %v", err)
	}
}

func TestUnreachableServerIsUnavailableAndDoesNotLeakThePassword(t *testing.T) {
	c, err := New(Config{BaseURL: "http://127.0.0.1:1", Realm: "tgs", ClientID: "tgs-backend", ClientSecret: testSecret, AllowInsecureHTTP: true, Timeout: 2 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.CreateUser(bg, "a@example.org", "super-secret-password")
	if apperr.KindOf(err) != apperr.KindUnavailable {
		t.Fatalf("kind = %v, want unavailable (err=%v)", apperr.KindOf(err), err)
	}
	if strings.Contains(err.Error(), "super-secret-password") || strings.Contains(err.Error(), testSecret) {
		t.Fatalf("the error leaks a secret: %v", err)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var hits int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()

	c, err := New(Config{BaseURL: srv.URL, Realm: "tgs", ClientID: "tgs-backend", ClientSecret: testSecret, AllowInsecureHTTP: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateUser(bg, "a@example.org", "super-secret-password"); apperr.CodeOf(err) != "idp_credentials_invalid" {
		t.Fatalf("err = %v, want idp_credentials_invalid for a redirected token request", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if hits != 1 {
		t.Fatalf("the server was called %d times, a redirect must not be followed", hits)
	}
}

func TestNewValidation(t *testing.T) {
	ok := Config{BaseURL: "https://auth.example.org", Realm: "tgs", ClientID: "c", ClientSecret: "s"}
	if _, err := New(ok, nil); err != nil {
		t.Fatalf("a valid configuration was rejected: %v", err)
	}
	if _, err := New(Config{BaseURL: "https://auth.example.org/", Realm: "tgs", ClientID: "c", ClientSecret: "s"}, nil); err != nil {
		t.Fatalf("a trailing slash must be accepted: %v", err)
	}

	mutations := map[string]func(c *Config){
		"empty address":       func(c *Config) { c.BaseURL = "" },
		"relative address":    func(c *Config) { c.BaseURL = "/auth" },
		"plain http":          func(c *Config) { c.BaseURL = "http://auth.example.org" },
		"unsupported scheme":  func(c *Config) { c.BaseURL = "ftp://auth.example.org" },
		"empty realm":         func(c *Config) { c.Realm = "" },
		"realm with a slash":  func(c *Config) { c.Realm = "a/b" },
		"no client ID":        func(c *Config) { c.ClientID = "" },
		"no client secret":    func(c *Config) { c.ClientSecret = "" },
		"negative timeout":    func(c *Config) { c.Timeout = -time.Second },
		"realm that is a URL": func(c *Config) { c.Realm = "master?x=1" },
	}
	for name, mutate := range mutations {
		cfg := ok
		mutate(&cfg)
		if _, err := New(cfg, nil); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid", name, err)
		}
	}
}
