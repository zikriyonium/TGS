package api

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/access"
	"github.com/zikriyonium/TGS/internal/identity/keycloakadmin"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

type farmersHarness struct {
	t       *testing.T
	handler http.Handler
}

func newFarmersHarness(t *testing.T, dir access.Directory) *farmersHarness {
	t.Helper()
	h := newHarness(t)

	if dir == nil {
		mem := access.NewMemoryDirectory()
		mem.Add(keycloakadmin.User{Subject: "sub-1", Email: "farmer@example.org", Enabled: true, EmailVerified: true})
		mem.Add(keycloakadmin.User{Subject: "sub-2", Email: "second@example.org", Enabled: true, EmailVerified: true})
		mem.Add(keycloakadmin.User{Subject: "sub-off", Email: "disabled@example.org", Enabled: false, EmailVerified: true})
		mem.Add(keycloakadmin.User{Subject: "sub-new", Email: "unverified@example.org", Enabled: true, EmailVerified: false})
		dir = mem
	}
	svc, err := access.NewService(access.Config{
		Store:     access.NewMemoryStore(mustID(t, stationA), mustID(t, stationB), mustID(t, stationC)),
		Directory: dir,
		Clock:     clock.NewFake(testNow),
	})
	if err != nil {
		t.Fatal(err)
	}
	f, err := NewFarmers(svc, h.reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &farmersHarness{t: t, handler: fakeAuth(testUsers())(f.Routes())}
}

func (h *farmersHarness) call(user, method, target, body string) response {
	contentType := ""
	if body != "" {
		contentType = "application/json"
	}
	return serveJSON(h.handler, user, method, target, body, contentType)
}

func farmersURL(station string) string { return "/v1/stations/" + station + "/farmers" }

func (h *farmersHarness) grant(user, station, email string) response {
	return h.call(user, http.MethodPost, farmersURL(station), `{"email":"`+email+`"}`)
}

func TestGrantListAndRevokeThroughTheAPI(t *testing.T) {
	h := newFarmersHarness(t, nil)

	r := h.grant("adminA", stationA, "Farmer@Example.org")
	body := decodeObject(t, r)
	id, _ := body["id"].(string)
	if r.code != http.StatusCreated || id == "" || body["email"] != "farmer@example.org" || body["created"] != true || body["granted_at"] != "2026-12-06T10:00:00Z" {
		t.Fatalf("grant: %d %s", r.code, r.body)
	}

	again := h.grant("adminA", stationA, "farmer@example.org")
	if again.code != http.StatusOK || decodeObject(t, again)["id"] != id || decodeObject(t, again)["created"] != false {
		t.Fatalf("granting again must answer 200 with the same access: %d %s", again.code, again.body)
	}
	if second := h.grant("adminA", stationA, "second@example.org"); second.code != http.StatusCreated {
		t.Fatalf("second grant: %d %s", second.code, second.body)
	}

	list := h.call("adminA", http.MethodGet, farmersURL(stationA), "")
	items, _ := decodeObject(t, list)["items"].([]any)
	first, _ := items[0].(map[string]any)
	if list.code != http.StatusOK || len(items) != 2 || first["id"] != id || first["email"] != "farmer@example.org" || decodeObject(t, list)["next_cursor"] != nil {
		t.Fatalf("list: %d %s", list.code, list.body)
	}

	page1 := h.call("adminA", http.MethodGet, farmersURL(stationA)+"?limit=1", "")
	cursor, _ := decodeObject(t, page1)["next_cursor"].(string)
	if p1, _ := decodeObject(t, page1)["items"].([]any); len(p1) != 1 || cursor == "" {
		t.Fatalf("first page: %d %s", page1.code, page1.body)
	}
	page2 := h.call("adminA", http.MethodGet, farmersURL(stationA)+"?limit=1&cursor="+url.QueryEscape(cursor), "")
	p2, _ := decodeObject(t, page2)["items"].([]any)
	last, _ := p2[0].(map[string]any)
	if len(p2) != 1 || last["email"] != "second@example.org" || decodeObject(t, page2)["next_cursor"] != nil {
		t.Fatalf("second page: %d %s", page2.code, page2.body)
	}

	del := h.call("adminA", http.MethodDelete, farmersURL(stationA)+"/"+id, "")
	if del.code != http.StatusNoContent || len(del.body) != 0 {
		t.Fatalf("revoke: %d %q", del.code, del.body)
	}
	if again := h.call("adminA", http.MethodDelete, farmersURL(stationA)+"/"+id, ""); again.code != http.StatusNoContent {
		t.Fatalf("revoking twice: %d", again.code)
	}
	after := h.call("adminA", http.MethodGet, farmersURL(stationA), "")
	if left, _ := decodeObject(t, after)["items"].([]any); len(left) != 1 {
		t.Fatalf("a revoked farmer must leave the list: %s", after.body)
	}
}

func TestFarmerGrantRefusals(t *testing.T) {
	h := newFarmersHarness(t, nil)

	tests := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"unknown address", `{"email":"nobody@example.org"}`, 404, "farmer_not_found"},
		{"disabled account", `{"email":"disabled@example.org"}`, 404, "farmer_not_found"},
		{"unverified address", `{"email":"unverified@example.org"}`, 409, "farmer_email_not_verified"},
		{"not an address", `{"email":"not-an-email"}`, 400, "email_invalid"},
		{"no address", `{}`, 400, "email_invalid"},
		{"unknown field", `{"email":"farmer@example.org","role":"station_admin"}`, 400, "body_invalid"},
		{"not JSON", `nope`, 400, "body_invalid"},
	}
	for _, tt := range tests {
		r := h.call("adminA", http.MethodPost, farmersURL(stationA), tt.body)
		if r.code != tt.status || errCode(t, r) != tt.code {
			t.Errorf("%s: %d %s, want %d/%s", tt.name, r.code, r.body, tt.status, tt.code)
		}
	}
	if r := serveJSON(h.handler, "adminA", http.MethodPost, farmersURL(stationA), `{"email":"farmer@example.org"}`, ""); r.code != http.StatusBadRequest || errCode(t, r) != "content_type_invalid" {
		t.Errorf("no content type: %d %s", r.code, r.body)
	}

	if r := h.call("adminA", http.MethodGet, farmersURL(stationA)+"?limit=0", ""); r.code != http.StatusBadRequest || errCode(t, r) != "limit_invalid" {
		t.Errorf("limit 0: %d %s", r.code, r.body)
	}
	if r := h.call("adminA", http.MethodGet, farmersURL(stationA)+"?limit=101", ""); r.code != http.StatusBadRequest || errCode(t, r) != "limit_invalid" {
		t.Errorf("limit 101: %d %s", r.code, r.body)
	}
	if r := h.call("adminA", http.MethodGet, farmersURL(stationA)+"?cursor=garbage", ""); r.code != http.StatusBadRequest || errCode(t, r) != "cursor_invalid" {
		t.Errorf("a bad cursor: %d %s", r.code, r.body)
	}
}

func TestRevokeOnlyReachesTheStationsOwnFarmers(t *testing.T) {
	h := newFarmersHarness(t, nil)
	onB := decodeObject(t, h.grant("admin", stationB, "farmer@example.org"))["id"].(string)

	r := h.call("adminA", http.MethodDelete, farmersURL(stationA)+"/"+onB, "")
	if r.code != http.StatusNotFound || errCode(t, r) != "farmer_access_not_found" {
		t.Fatalf("revoking another station's farmer: %d %s", r.code, r.body)
	}
	for _, id := range []string{"999999", "abc"} {
		if r := h.call("adminA", http.MethodDelete, farmersURL(stationA)+"/"+id, ""); r.code != http.StatusNotFound || errCode(t, r) != "farmer_access_not_found" {
			t.Errorf("revoking %q: %d %s", id, r.code, r.body)
		}
	}
	if list := h.call("admin", http.MethodGet, farmersURL(stationB), ""); len(items(&harness{t: t}, list)) != 1 {
		t.Fatalf("the farmer of station B must still have access: %s", list.body)
	}
}

func TestFarmerEndpointsPermissions(t *testing.T) {
	h := newFarmersHarness(t, nil)
	target := farmersURL(stationA)

	calls := []struct{ method, target, body string }{
		{http.MethodGet, target, ""},
		{http.MethodPost, target, `{"email":"farmer@example.org"}`},
		{http.MethodDelete, target + "/1", ""},
	}
	for _, c := range calls {
		r := h.call("farmerA", c.method, c.target, c.body)
		if r.code != http.StatusForbidden || errCode(t, r) != "permission_denied" {
			t.Errorf("a farmer must not manage farmers (%s): %d %s", c.method, r.code, r.body)
		}
		for _, user := range []string{"farmerB", "developer", "stranger"} {
			r := h.call(user, c.method, c.target, c.body)
			if r.code != http.StatusNotFound || errCode(t, r) != "station_not_found" {
				t.Errorf("%s %s: %d %s, want 404 station_not_found", user, c.method, r.code, r.body)
			}
		}
		if r := h.call("", c.method, c.target, c.body); r.code != http.StatusUnauthorized {
			t.Errorf("%s without credentials: %d, want 401", c.method, r.code)
		}
	}

	if r := h.grant("adminA", stationB, "farmer@example.org"); r.code != http.StatusNotFound || errCode(t, r) != "station_not_found" {
		t.Errorf("a station admin must not manage another station: %d %s", r.code, r.body)
	}
	if r := h.grant("admin", stationA, "farmer@example.org"); r.code != http.StatusCreated {
		t.Errorf("a platform admin may manage any station: %d %s", r.code, r.body)
	}
	for _, target := range []string{
		"/v1/stations/018f0000-0000-7000-8000-0000000000ee/farmers",
		"/v1/stations/not-a-uuid/farmers",
	} {
		if r := h.call("admin", http.MethodGet, target, ""); r.code != http.StatusNotFound || errCode(t, r) != "station_not_found" {
			t.Errorf("GET %s: %d %s", target, r.code, r.body)
		}
	}
}

type brokenDirectory struct{}

func (brokenDirectory) FindByEmail(context.Context, string) (keycloakadmin.User, error) {
	return keycloakadmin.User{}, apperr.New(apperr.KindUnavailable, "idp_unavailable", "the identity provider is unreachable")
}

func (brokenDirectory) Email(context.Context, string) (string, error) {
	return "", apperr.New(apperr.KindUnavailable, "idp_unavailable", "the identity provider is unreachable")
}

func TestAnIdentityProviderOutageIs503(t *testing.T) {
	h := newFarmersHarness(t, brokenDirectory{})

	r := h.grant("adminA", stationA, "farmer@example.org")
	if r.code != http.StatusServiceUnavailable || errCode(t, r) != "idp_unavailable" || r.header.Get("Retry-After") == "" {
		t.Fatalf("%d %s (Retry-After %q)", r.code, r.body, r.header.Get("Retry-After"))
	}
	if list := h.call("adminA", http.MethodGet, farmersURL(stationA), ""); list.code != http.StatusOK {
		t.Fatalf("listing must not depend on the identity provider: %d %s", list.code, list.body)
	}
}

func TestNewFarmersValidation(t *testing.T) {
	h := newHarness(t)
	svc, err := access.NewService(access.Config{Store: access.NewMemoryStore(), Directory: access.NewMemoryDirectory(), Clock: clock.NewFake(testNow)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewFarmers(nil, h.reader, nil); err == nil {
		t.Error("no access service must be refused")
	}
	if _, err := NewFarmers(svc, nil, nil); err == nil {
		t.Error("no reader must be refused")
	}
	_ = time.Second
}
