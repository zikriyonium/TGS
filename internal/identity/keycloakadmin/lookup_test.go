package keycloakadmin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

type lookupServer struct {
	srv *httptest.Server

	mu     sync.Mutex
	users  []map[string]any
	query  url.Values
	status int
}

func newLookupServer(t *testing.T, users []map[string]any) *lookupServer {
	t.Helper()
	f := &lookupServer{users: users, status: http.StatusOK}
	mux := http.NewServeMux()

	mux.HandleFunc("POST /realms/tgs/protocol/openid-connect/token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"access_token":"lookup-token","expires_in":300,"token_type":"Bearer"}`)
	})
	mux.HandleFunc("GET /admin/realms/tgs/users", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer lookup-token" {
			http.Error(w, `{}`, http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.query = r.URL.Query()
		if f.status != http.StatusOK {
			http.Error(w, `{}`, f.status)
			return
		}
		var found []map[string]any
		for _, u := range f.users {
			if email, _ := u["email"].(string); strings.EqualFold(email, f.query.Get("email")) {
				found = append(found, u)
			}
		}
		_ = json.NewEncoder(w).Encode(found)
	})

	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *lookupServer) client(t *testing.T) *Client {
	t.Helper()
	c, err := New(Config{BaseURL: f.srv.URL, Realm: "tgs", ClientID: "tgs-backend", ClientSecret: testSecret, AllowInsecureHTTP: true}, clock.NewFake(testNow))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestFindByEmail(t *testing.T) {
	f := newLookupServer(t, []map[string]any{
		{"id": "00000000-0000-4000-8000-000000000001", "email": "farmer@example.org", "enabled": true, "emailVerified": true},
		{"id": "00000000-0000-4000-8000-000000000002", "email": "new@example.org", "enabled": false, "emailVerified": false},
		{"id": "00000000-0000-4000-8000-000000000003", "email": "plus+tag@example.org", "enabled": true, "emailVerified": true},
	})
	c := f.client(t)

	u, err := c.FindByEmail(bg, "farmer@example.org")
	if err != nil || u.Subject != "00000000-0000-4000-8000-000000000001" || u.Email != "farmer@example.org" || !u.Enabled || !u.EmailVerified {
		t.Fatalf("FindByEmail() = %+v, %v", u, err)
	}
	if f.query.Get("exact") != "true" {
		t.Fatalf("the search must be exact, query = %v", f.query)
	}

	pending, err := c.FindByEmail(bg, "new@example.org")
	if err != nil || pending.Enabled || pending.EmailVerified {
		t.Fatalf("FindByEmail() of a new account = %+v, %v; the flags must be reported as they are", pending, err)
	}

	if plus, err := c.FindByEmail(bg, "plus+tag@example.org"); err != nil || plus.Subject != "00000000-0000-4000-8000-000000000003" {
		t.Fatalf("an address with a plus sign: %+v, %v", plus, err)
	}
	if f.query.Get("email") != "plus+tag@example.org" {
		t.Fatalf("the address must reach the server unchanged, got %q", f.query.Get("email"))
	}

	if _, err := c.FindByEmail(bg, "nobody@example.org"); apperr.CodeOf(err) != "idp_user_not_found" || apperr.KindOf(err) != apperr.KindNotFound {
		t.Fatalf("an unknown address: %v", err)
	}
}

func TestFindByEmailRefusesBadInput(t *testing.T) {
	f := newLookupServer(t, nil)
	c := f.client(t)

	for _, bad := range []string{"", strings.Repeat("a", 255), "a@example.org\nb@example.org", "a\x00@example.org"} {
		if _, err := c.FindByEmail(bg, bad); apperr.CodeOf(err) != "idp_rejected" {
			t.Errorf("FindByEmail(%q) = %v, want idp_rejected", bad, err)
		}
	}
}

func TestFindByEmailMapsProblems(t *testing.T) {
	two := []map[string]any{
		{"id": "00000000-0000-4000-8000-000000000001", "email": "same@example.org", "enabled": true, "emailVerified": true},
		{"id": "00000000-0000-4000-8000-000000000002", "email": "same@example.org", "enabled": true, "emailVerified": true},
	}
	if _, err := newLookupServer(t, two).client(t).FindByEmail(bg, "same@example.org"); apperr.CodeOf(err) != "idp_unexpected_response" {
		t.Errorf("two accounts with one address: %v", err)
	}

	badID := []map[string]any{{"id": "not-a-uuid", "email": "x@example.org", "enabled": true, "emailVerified": true}}
	if _, err := newLookupServer(t, badID).client(t).FindByEmail(bg, "x@example.org"); apperr.CodeOf(err) != "idp_unexpected_response" {
		t.Errorf("an account without a valid ID: %v", err)
	}

	f := newLookupServer(t, nil)
	f.status = http.StatusServiceUnavailable
	if _, err := f.client(t).FindByEmail(bg, "x@example.org"); apperr.CodeOf(err) != "idp_unavailable" || apperr.KindOf(err) != apperr.KindUnavailable {
		t.Errorf("a failing identity provider: %v", err)
	}

	f.status = http.StatusForbidden
	if _, err := f.client(t).FindByEmail(bg, "x@example.org"); apperr.CodeOf(err) != "idp_credentials_invalid" {
		t.Errorf("a service account that may not read users: %v", err)
	}
}
