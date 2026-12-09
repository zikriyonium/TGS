package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/signup"
)

const adminPassword = "a-very-long-password"

type adminHarness struct {
	t      *testing.T
	admin  http.Handler
	public http.Handler
	svc    *signup.Service
	store  *signup.MemoryStore
	idp    *signup.MemoryIdentity
}

func newAdminHarness(t *testing.T) *adminHarness {
	t.Helper()
	store := signup.NewMemoryStore(mustID(t, stationA), mustID(t, stationB))
	idp := signup.NewMemoryIdentity()
	svc, err := signup.NewService(signup.Deps{Store: store, Identity: idp, Clock: clock.NewFake(testNow)})
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewAdmin(svc, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &adminHarness{t: t, admin: fakeAuth(testUsers())(a.Routes()), public: a.PublicRoutes(), svc: svc, store: store, idp: idp}
}

func serveJSON(h http.Handler, user, method, target, body, contentType string) response {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return response{code: rec.Code, body: rec.Body.Bytes(), header: rec.Header()}
}

func (h *adminHarness) adminCall(user, method, target, body string) response {
	contentType := ""
	if body != "" {
		contentType = "application/json"
	}
	return serveJSON(h.admin, user, method, target, body, contentType)
}

func (h *adminHarness) signUp(body string) response {
	return serveJSON(h.public, "", http.MethodPost, "/v1/signup/station-admin", body, "application/json")
}

func decodeObject(t *testing.T, r response) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatalf("body is not a JSON object: %q", r.body)
	}
	return m
}

func errCode(t *testing.T, r response) string {
	t.Helper()
	detail, _ := decodeObject(t, r)["error"].(map[string]any)
	code, _ := detail["code"].(string)
	return code
}

func signUpBody(code, email, password string) string {
	raw, _ := json.Marshal(map[string]string{"code": code, "email": email, "password": password})
	return string(raw)
}

func (h *adminHarness) newInvite() string {
	h.t.Helper()
	r := h.adminCall("admin", http.MethodPost, "/v1/admin/invites", `{"station_id":"`+stationA+`"}`)
	if r.code != http.StatusCreated {
		h.t.Fatalf("creating an invite: %d %s", r.code, r.body)
	}
	code, _ := decodeObject(h.t, r)["code"].(string)
	return code
}

func TestSignUpWorkflowThroughTheAPI(t *testing.T) {
	h := newAdminHarness(t)

	created := h.adminCall("admin", http.MethodPost, "/v1/admin/invites", `{"station_id":"`+stationA+`"}`)
	body := decodeObject(t, created)
	code, _ := body["code"].(string)
	if created.code != http.StatusCreated || !signup.ValidCodeFormat(code) || body["station_id"] != stationA ||
		body["expires_at"] != "2026-12-13T10:00:00Z" || body["id"] == "" {
		t.Fatalf("create invite: %d %s", created.code, created.body)
	}
	if created.header.Get("Cache-Control") != "no-store" {
		t.Fatal("a response carrying an invite code must not be cached")
	}

	signedUp := h.signUp(signUpBody(code, "New.Admin@Example.org", adminPassword))
	su := decodeObject(t, signedUp)
	if signedUp.code != http.StatusAccepted || su["status"] != "pending" || su["request_id"] == "" {
		t.Fatalf("sign-up: %d %s", signedUp.code, signedUp.body)
	}
	requestID, _ := su["request_id"].(string)

	list := h.adminCall("admin", http.MethodGet, "/v1/admin/signup-requests", "")
	items, _ := decodeObject(t, list)["items"].([]any)
	if list.code != http.StatusOK || len(items) != 1 {
		t.Fatalf("list: %d %s", list.code, list.body)
	}
	item, _ := items[0].(map[string]any)
	if item["id"] != requestID || item["email"] != "new.admin@example.org" || item["status"] != "pending" ||
		item["station_id"] != stationA || item["decided_at"] != nil {
		t.Fatalf("pending item = %v", item)
	}

	subject, ok := h.idp.FindByEmail("new.admin@example.org")
	if !ok || h.idp.Enabled(subject) {
		t.Fatalf("the account must exist and be disabled until approval (found=%v)", ok)
	}

	approved := h.adminCall("admin", http.MethodPost, "/v1/admin/signup-requests/"+requestID+"/approve", "")
	a := decodeObject(t, approved)
	if approved.code != http.StatusOK || a["status"] != "approved" || a["decided_at"] != "2026-12-06T10:00:00Z" {
		t.Fatalf("approve: %d %s", approved.code, approved.body)
	}
	if !h.idp.Enabled(subject) {
		t.Fatal("the account must be enabled after approval")
	}
	if admins := h.store.StationAdmins(mustID(t, stationA)); len(admins) != 1 || admins[0] != subject {
		t.Fatalf("station admins = %v", admins)
	}

	if again := h.adminCall("admin", http.MethodPost, "/v1/admin/signup-requests/"+requestID+"/approve", ""); again.code != http.StatusOK {
		t.Fatalf("approving twice: %d %s", again.code, again.body)
	}
	rejected := h.adminCall("admin", http.MethodPost, "/v1/admin/signup-requests/"+requestID+"/reject", "")
	if rejected.code != http.StatusConflict || errCode(t, rejected) != "request_already_approved" {
		t.Fatalf("rejecting an approved request: %d %s", rejected.code, rejected.body)
	}

	empty := h.adminCall("admin", http.MethodGet, "/v1/admin/signup-requests", "")
	if got, _ := decodeObject(t, empty)["items"].([]any); len(got) != 0 {
		t.Fatalf("a decided request is no longer pending: %s", empty.body)
	}
}

func TestRejectThroughTheAPI(t *testing.T) {
	h := newAdminHarness(t)
	signedUp := h.signUp(signUpBody(h.newInvite(), "x@example.org", adminPassword))
	requestID, _ := decodeObject(t, signedUp)["request_id"].(string)

	r := h.adminCall("admin", http.MethodPost, "/v1/admin/signup-requests/"+requestID+"/reject", "")
	if r.code != http.StatusOK || decodeObject(t, r)["status"] != "rejected" {
		t.Fatalf("reject: %d %s", r.code, r.body)
	}
	if h.idp.Len() != 0 {
		t.Fatal("a rejected account must be deleted")
	}
	if approve := h.adminCall("admin", http.MethodPost, "/v1/admin/signup-requests/"+requestID+"/approve", ""); approve.code != http.StatusConflict || errCode(t, approve) != "request_already_rejected" {
		t.Fatalf("approving a rejected request: %d %s", approve.code, approve.body)
	}
}

func TestPublicSignUpRejectsBadRequests(t *testing.T) {
	h := newAdminHarness(t)
	code := h.newInvite()
	unknown, err := signup.NewInviteCode(nil)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name        string
		body        string
		contentType string
		status      int
		code        string
	}{
		{"malformed code", signUpBody("nope", "a@example.org", adminPassword), "application/json", 400, "invite_invalid"},
		{"unknown code", signUpBody(unknown, "a@example.org", adminPassword), "application/json", 400, "invite_invalid"},
		{"weak password", signUpBody(code, "a@example.org", "short"), "application/json", 400, "password_invalid"},
		{"bad e-mail", signUpBody(code, "not-an-email", adminPassword), "application/json", 400, "email_invalid"},
		{"no content type", signUpBody(code, "a@example.org", adminPassword), "", 400, "content_type_invalid"},
		{"unknown field", `{"code":"x","email":"a@example.org","password":"a-very-long-password","admin":true}`, "application/json", 400, "body_invalid"},
		{"not JSON", `nope`, "application/json", 400, "body_invalid"},
		{"body too large", signUpBody(code, "a@example.org", strings.Repeat("p", 3000)), "application/json", 400, "body_too_large"},
	}
	for _, tt := range tests {
		r := serveJSON(h.public, "", http.MethodPost, "/v1/signup/station-admin", tt.body, tt.contentType)
		if r.code != tt.status || errCode(t, r) != tt.code {
			t.Errorf("%s: %d %s, want %d/%s", tt.name, r.code, r.body, tt.status, tt.code)
		}
		if strings.Contains(string(r.body), adminPassword) {
			t.Errorf("%s: the response contains the password", tt.name)
		}
	}
	if h.idp.Len() != 0 {
		t.Fatalf("no refused request may create an account, accounts = %d", h.idp.Len())
	}

	if ok := h.signUp(signUpBody(code, "a@example.org", adminPassword)); ok.code != http.StatusAccepted {
		t.Fatalf("the invite must still work after refused attempts: %d %s", ok.code, ok.body)
	}
	if used := h.signUp(signUpBody(code, "b@example.org", adminPassword)); used.code != 400 || errCode(t, used) != "invite_invalid" {
		t.Fatalf("a used invite: %d %s", used.code, used.body)
	}
}

func TestPublicSignUpWithATakenEmail(t *testing.T) {
	h := newAdminHarness(t)
	if r := h.signUp(signUpBody(h.newInvite(), "taken@example.org", adminPassword)); r.code != http.StatusAccepted {
		t.Fatalf("first sign-up: %d %s", r.code, r.body)
	}

	second := h.newInvite()
	r := h.signUp(signUpBody(second, "taken@example.org", adminPassword))
	if r.code != http.StatusConflict || errCode(t, r) != "email_unavailable" {
		t.Fatalf("taken e-mail: %d %s", r.code, r.body)
	}
	if retry := h.signUp(signUpBody(second, "free@example.org", adminPassword)); retry.code != http.StatusAccepted {
		t.Fatalf("the invite must be free again after a taken e-mail address: %d %s", retry.code, retry.body)
	}
}

func TestAdminEndpointsLookNonexistentToEveryoneWithoutPermission(t *testing.T) {
	h := newAdminHarness(t)
	id := "00000000-0000-4000-8000-000000000001"

	calls := []struct{ method, target, body string }{
		{http.MethodPost, "/v1/admin/invites", `{"station_id":"` + stationA + `"}`},
		{http.MethodGet, "/v1/admin/signup-requests", ""},
		{http.MethodPost, "/v1/admin/signup-requests/" + id + "/approve", ""},
		{http.MethodPost, "/v1/admin/signup-requests/" + id + "/reject", ""},
	}
	for _, user := range []string{"farmerA", "adminA", "developer", "stranger"} {
		for _, c := range calls {
			r := h.adminCall(user, c.method, c.target, c.body)
			if r.code != http.StatusNotFound || errCode(t, r) != "route_not_found" {
				t.Errorf("%s %s %s: %d %s, want 404 route_not_found", user, c.method, c.target, r.code, r.body)
			}
		}
	}
	for _, c := range calls {
		if r := h.adminCall("", c.method, c.target, c.body); r.code != http.StatusUnauthorized {
			t.Errorf("%s %s without credentials: %d, want 401", c.method, c.target, r.code)
		}
	}
	if r := h.adminCall("admin", http.MethodGet, "/v1/admin/nothing", ""); r.code != http.StatusNotFound || errCode(t, r) != "route_not_found" {
		t.Errorf("an unknown admin route: %d %s", r.code, r.body)
	}
}

func TestCreateInviteValidation(t *testing.T) {
	h := newAdminHarness(t)

	tests := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"no station", `{}`, 400, "station_id_invalid"},
		{"station that is not a UUID", `{"station_id":"TANZILREOTI"}`, 400, "station_id_invalid"},
		{"unknown station", `{"station_id":"018f0000-0000-7000-8000-0000000000ee"}`, 404, "station_not_found"},
		{"zero hours", `{"station_id":"` + stationA + `","expires_in_hours":0}`, 400, "invite_ttl_invalid"},
		{"too many hours", `{"station_id":"` + stationA + `","expires_in_hours":337}`, 400, "invite_ttl_invalid"},
		{"negative hours", `{"station_id":"` + stationA + `","expires_in_hours":-1}`, 400, "invite_ttl_invalid"},
		{"unknown field", `{"station_id":"` + stationA + `","role":"platform_admin"}`, 400, "body_invalid"},
	}
	for _, tt := range tests {
		r := h.adminCall("admin", http.MethodPost, "/v1/admin/invites", tt.body)
		if r.code != tt.status || errCode(t, r) != tt.code {
			t.Errorf("%s: %d %s, want %d/%s", tt.name, r.code, r.body, tt.status, tt.code)
		}
	}

	r := h.adminCall("admin", http.MethodPost, "/v1/admin/invites", `{"station_id":"`+stationB+`","expires_in_hours":24}`)
	if r.code != http.StatusCreated || decodeObject(t, r)["expires_at"] != testNow.Add(24*time.Hour).Format(time.RFC3339) {
		t.Fatalf("a one-day invite: %d %s", r.code, r.body)
	}
}

func TestDecisionEndpointsRejectBadIDs(t *testing.T) {
	h := newAdminHarness(t)
	for _, id := range []string{"not-a-uuid", "00000000-0000-4000-8000-0000000000ff"} {
		for _, action := range []string{"approve", "reject"} {
			r := h.adminCall("admin", http.MethodPost, "/v1/admin/signup-requests/"+id+"/"+action, "")
			if r.code != http.StatusNotFound || errCode(t, r) != "signup_request_not_found" {
				t.Errorf("%s %s: %d %s", action, id, r.code, r.body)
			}
		}
	}
}

func TestPublicRoutesServeOnlyTheSignUp(t *testing.T) {
	h := newAdminHarness(t)
	for _, target := range []string{"/v1/admin/invites", "/v1/me", "/v1/stations"} {
		r := serveJSON(h.public, "", http.MethodPost, target, "{}", "application/json")
		if r.code != http.StatusNotFound || errCode(t, r) != "route_not_found" {
			t.Errorf("%s on the public routes: %d %s", target, r.code, r.body)
		}
	}
	if r := serveJSON(h.public, "", http.MethodGet, "/v1/signup/station-admin", "", ""); r.code == http.StatusAccepted || r.code == http.StatusOK {
		t.Errorf("a GET on the sign-up endpoint must not succeed: %d", r.code)
	}
}

func TestNewAdminValidation(t *testing.T) {
	if _, err := NewAdmin(nil, nil); err == nil {
		t.Fatal("a nil sign-up service must be refused")
	}
}
