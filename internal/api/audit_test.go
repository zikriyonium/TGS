package api

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/audit"
)

type auditHarness struct {
	handler http.Handler
}

func newAuditHarness(t *testing.T) *auditHarness {
	t.Helper()
	store := audit.NewMemoryStore()
	events := []audit.Event{
		{At: testNow, Source: "api", Action: "station_created", Actor: "admin-1", Station: stationA, Details: map[string]string{"code": "TANZILAAAA"}},
		{At: testNow.Add(time.Minute), Source: "api", Action: "device_bound", Actor: "admin-1", Station: stationA, Device: "ESP32-S3-SIM-000001"},
		{At: testNow.Add(2 * time.Minute), Source: "worker", Action: "command_answered", Station: stationB, Subject: "sub-1", Target: "cmd-1"},
		{At: testNow.Add(3 * time.Minute), Source: "api", Action: "farmer_granted", Actor: "admin-2", Station: stationB, Subject: "sub-2"},
	}
	if err := store.Insert(context.Background(), events); err != nil {
		t.Fatal(err)
	}
	a, err := NewAudit(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &auditHarness{handler: fakeAuth(testUsers())(a.Routes())}
}

func (h *auditHarness) get(user, query string) response {
	return serveJSON(h.handler, user, http.MethodGet, "/v1/admin/audit"+query, "", "")
}

func auditActions(t *testing.T, r response) []string {
	t.Helper()
	list, _ := decodeObject(t, r)["items"].([]any)
	var out []string
	for _, item := range list {
		m, _ := item.(map[string]any)
		action, _ := m["action"].(string)
		out = append(out, action)
	}
	return out
}

func sameActions(got []string, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestAuditListAndFilters(t *testing.T) {
	h := newAuditHarness(t)

	r := h.get("admin", "")
	if got := auditActions(t, r); r.code != http.StatusOK || !sameActions(got, "farmer_granted", "command_answered", "device_bound", "station_created") {
		t.Fatalf("list: %d %v; newest first", r.code, got)
	}
	list, _ := decodeObject(t, r)["items"].([]any)
	first, _ := list[0].(map[string]any)
	if first["id"] != "4" || first["occurred_at"] != "2026-12-06T10:03:00Z" || first["source"] != "api" || first["actor"] != "admin-2" ||
		first["station_id"] != stationB || first["subject"] != "sub-2" || first["device_id"] != nil || first["target"] != nil {
		t.Fatalf("first item = %v", first)
	}
	last, _ := list[3].(map[string]any)
	if details, _ := last["details"].(map[string]any); details["code"] != "TANZILAAAA" {
		t.Fatalf("details = %v", last["details"])
	}

	tests := []struct {
		query string
		want  []string
	}{
		{"?station_id=" + stationA, []string{"device_bound", "station_created"}},
		{"?actor=admin-1", []string{"device_bound", "station_created"}},
		{"?action=farmer_granted", []string{"farmer_granted"}},
		{"?subject=sub-1", []string{"command_answered"}},
		{"?from=" + url.QueryEscape("2026-12-06T10:01:00Z") + "&to=" + url.QueryEscape("2026-12-06T10:03:00Z"), []string{"command_answered", "device_bound"}},
		{"?actor=nobody", nil},
	}
	for _, tt := range tests {
		if got := auditActions(t, h.get("admin", tt.query)); !sameActions(got, tt.want...) {
			t.Errorf("%s: %v, want %v", tt.query, got, tt.want)
		}
	}
}

func TestAuditPagination(t *testing.T) {
	h := newAuditHarness(t)

	page1 := h.get("admin", "?limit=3")
	cursor, _ := decodeObject(t, page1)["next_cursor"].(string)
	if got := auditActions(t, page1); !sameActions(got, "farmer_granted", "command_answered", "device_bound") || cursor == "" {
		t.Fatalf("first page = %v, cursor %q", got, cursor)
	}
	page2 := h.get("admin", "?limit=3&cursor="+url.QueryEscape(cursor))
	if got := auditActions(t, page2); !sameActions(got, "station_created") || decodeObject(t, page2)["next_cursor"] != nil {
		t.Fatalf("second page = %v", got)
	}
}

func TestAuditRefusals(t *testing.T) {
	h := newAuditHarness(t)

	tests := []struct {
		query string
		code  string
	}{
		{"?station_id=nope", "station_id_invalid"},
		{"?from=yesterday", "time_invalid"},
		{"?to=2026-13-45", "time_invalid"},
		{"?from=" + url.QueryEscape("2026-12-06T10:03:00Z") + "&to=" + url.QueryEscape("2026-12-06T10:00:00Z"), "time_range_invalid"},
		{"?limit=0", "limit_invalid"},
		{"?limit=501", "limit_invalid"},
		{"?cursor=garbage", "cursor_invalid"},
		{"?actor=" + string(make([]byte, 300)), "filter_invalid"},
	}
	for _, tt := range tests {
		r := h.get("admin", tt.query)
		if r.code != http.StatusBadRequest || errCode(t, r) != tt.code {
			t.Errorf("%q: %d %s, want 400/%s", tt.query, r.code, r.body, tt.code)
		}
	}
}

func TestAuditIsForPlatformAdminsOnly(t *testing.T) {
	h := newAuditHarness(t)

	for _, user := range []string{"adminA", "farmerA", "developer", "stranger"} {
		if r := h.get(user, ""); r.code != http.StatusNotFound || errCode(t, r) != "route_not_found" {
			t.Errorf("%s: %d %s, want 404 route_not_found", user, r.code, r.body)
		}
	}
	if r := h.get("", ""); r.code != http.StatusUnauthorized {
		t.Errorf("without credentials: %d, want 401", r.code)
	}
	if r := serveJSON(h.handler, "admin", http.MethodGet, "/v1/admin/nothing", "", ""); r.code != http.StatusNotFound || errCode(t, r) != "route_not_found" {
		t.Errorf("an unknown route: %d %s", r.code, r.body)
	}
}

func TestNewAuditValidation(t *testing.T) {
	if _, err := NewAudit(nil, nil); err == nil {
		t.Fatal("no reader must be refused")
	}
}
