package api

import (
	"net/http"
	"net/url"
	"testing"
	"time"
	"context"
	
	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/commands"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/stations"
)

type commandsHarness struct {
	t       *testing.T
	handler http.Handler
	clk     *clock.Fake
}

func newCommandsHarness(t *testing.T) *commandsHarness {
	t.Helper()
	h := newHarness(t)
	repo := stations.NewMemoryRepository()
	for _, spec := range [][3]string{{stationA, "TANZILAAAA", "ESP32-S3-CMD-00000A"}, {stationB, "TANZILBBBB", "ESP32-S3-CMD-00000B"}, {stationC, "TANZILCCCC", ""}} {
		id := mustID(t, spec[0])
		err := repo.Create(bg(), stations.Station{
			ID: id, Code: stations.StationCode(spec[1]), Name: spec[1][6:], Village: "V", District: spec[1],
			State: "Uttar Pradesh", CreatedAt: testNow.Add(-72 * time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		if spec[2] != "" {
			if err := repo.BindDevice(bg(), stations.Binding{StationID: id, DeviceID: devicesID(spec[2]), From: testNow.Add(-48 * time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}
	}

	clk := clock.NewFake(testNow)
	svc, err := commands.NewService(commands.Config{Store: commands.NewMemoryStore(), Stations: repo, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewCommands(svc, h.reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &commandsHarness{t: t, handler: fakeAuth(testUsers())(c.Routes()), clk: clk}
}

func (h *commandsHarness) call(user, method, target, body string) response {
	contentType := ""
	if body != "" {
		contentType = "application/json"
	}
	return serveJSON(h.handler, user, method, target, body, contentType)
}

func commandsURL(station string) string { return "/v1/stations/" + station + "/commands" }

func TestIssueGetListAndCancelThroughTheAPI(t *testing.T) {
	h := newCommandsHarness(t)

	r := h.call("adminA", http.MethodPost, commandsURL(stationA), `{"type":"set_sampling_interval","params":{"interval_s":30}}`)
	body := decodeObject(t, r)
	id, _ := body["id"].(string)
	params, _ := body["params"].(map[string]any)
	if r.code != http.StatusCreated || !commands.ValidID(id) || body["type"] != "set_sampling_interval" || body["status"] != "pending" ||
		body["seq"] != float64(1) || params["interval_s"] != float64(30) || body["device_id"] != "ESP32-S3-CMD-00000A" ||
		body["created_at"] != "2026-12-06T10:00:00Z" || body["expires_at"] != "2026-12-06T11:00:00Z" ||
		body["sent_at"] != nil || body["answered_at"] != nil || body["detail"] != nil || body["attempts"] != float64(0) {
		t.Fatalf("issue: %d %s", r.code, r.body)
	}

	second := h.call("adminA", http.MethodPost, commandsURL(stationA), `{"type":"reboot","ttl_seconds":120}`)
	sb := decodeObject(t, second)
	secondID, _ := sb["id"].(string)
	if second.code != http.StatusCreated || sb["seq"] != float64(2) || sb["expires_at"] != "2026-12-06T10:02:00Z" {
		t.Fatalf("second command: %d %s", second.code, second.body)
	}

	got := h.call("adminA", http.MethodGet, commandsURL(stationA)+"/"+id, "")
	if got.code != http.StatusOK || decodeObject(t, got)["id"] != id {
		t.Fatalf("get: %d %s", got.code, got.body)
	}

	list := h.call("adminA", http.MethodGet, commandsURL(stationA), "")
	items, _ := decodeObject(t, list)["items"].([]any)
	newest, _ := items[0].(map[string]any)
	if list.code != http.StatusOK || len(items) != 2 || newest["id"] != secondID || decodeObject(t, list)["next_cursor"] != nil {
		t.Fatalf("list must show the newest first: %d %s", list.code, list.body)
	}

	page1 := h.call("adminA", http.MethodGet, commandsURL(stationA)+"?limit=1", "")
	cursor, _ := decodeObject(t, page1)["next_cursor"].(string)
	if p1, _ := decodeObject(t, page1)["items"].([]any); len(p1) != 1 || cursor == "" {
		t.Fatalf("first page: %d %s", page1.code, page1.body)
	}
	page2 := h.call("adminA", http.MethodGet, commandsURL(stationA)+"?limit=1&cursor="+url.QueryEscape(cursor), "")
	p2, _ := decodeObject(t, page2)["items"].([]any)
	older, _ := p2[0].(map[string]any)
	if len(p2) != 1 || older["id"] != id || decodeObject(t, page2)["next_cursor"] != nil {
		t.Fatalf("second page: %d %s", page2.code, page2.body)
	}

	cancelled := h.call("adminA", http.MethodPost, commandsURL(stationA)+"/"+id+"/cancel", "")
	if cancelled.code != http.StatusOK || decodeObject(t, cancelled)["status"] != "cancelled" {
		t.Fatalf("cancel: %d %s", cancelled.code, cancelled.body)
	}
	if again := h.call("adminA", http.MethodPost, commandsURL(stationA)+"/"+id+"/cancel", ""); again.code != http.StatusOK {
		t.Fatalf("cancelling twice: %d %s", again.code, again.body)
	}
}

func TestCommandRefusals(t *testing.T) {
	h := newCommandsHarness(t)

	tests := []struct {
		name   string
		target string
		body   string
		status int
		code   string
	}{
		{"unknown type", commandsURL(stationA), `{"type":"format_disk"}`, 400, "command_type_invalid"},
		{"no type", commandsURL(stationA), `{}`, 400, "command_type_invalid"},
		{"interval too short", commandsURL(stationA), `{"type":"set_sampling_interval","params":{"interval_s":1}}`, 400, "command_params_invalid"},
		{"parameters a reboot does not take", commandsURL(stationA), `{"type":"reboot","params":{"delay":5}}`, 400, "command_params_invalid"},
		{"ttl too short", commandsURL(stationA), `{"type":"reboot","ttl_seconds":5}`, 400, "command_ttl_invalid"},
		{"ttl too long", commandsURL(stationA), `{"type":"reboot","ttl_seconds":100000}`, 400, "command_ttl_invalid"},
		{"unknown field", commandsURL(stationA), `{"type":"reboot","force":true}`, 400, "body_invalid"},
		{"not JSON", commandsURL(stationA), `nope`, 400, "body_invalid"},
		{"a station without a device", commandsURL(stationC), `{"type":"reboot"}`, 409, "station_has_no_device"},
	}
	for _, tt := range tests {
		r := h.call("admin", http.MethodPost, tt.target, tt.body)
		if r.code != tt.status || errCode(t, r) != tt.code {
			t.Errorf("%s: %d %s, want %d/%s", tt.name, r.code, r.body, tt.status, tt.code)
		}
	}
	if r := serveJSON(h.handler, "adminA", http.MethodPost, commandsURL(stationA), `{"type":"reboot"}`, ""); r.code != http.StatusBadRequest || errCode(t, r) != "content_type_invalid" {
		t.Errorf("no content type: %d %s", r.code, r.body)
	}

	for _, target := range []string{commandsURL(stationA) + "/not-an-id", commandsURL(stationA) + "/00000000-0000-4000-8000-0000000000ff"} {
		if r := h.call("adminA", http.MethodGet, target, ""); r.code != http.StatusNotFound || errCode(t, r) != "command_not_found" {
			t.Errorf("GET %s: %d %s", target, r.code, r.body)
		}
	}
	if r := h.call("adminA", http.MethodGet, commandsURL(stationA)+"?limit=0", ""); r.code != http.StatusBadRequest || errCode(t, r) != "limit_invalid" {
		t.Errorf("limit 0: %d %s", r.code, r.body)
	}
	if r := h.call("adminA", http.MethodGet, commandsURL(stationA)+"?cursor=garbage", ""); r.code != http.StatusBadRequest || errCode(t, r) != "cursor_invalid" {
		t.Errorf("a bad cursor: %d %s", r.code, r.body)
	}
}

func TestACommandOfAnotherStationIsNotReachable(t *testing.T) {
	h := newCommandsHarness(t)
	onB := decodeObject(t, h.call("admin", http.MethodPost, commandsURL(stationB), `{"type":"reboot"}`))["id"].(string)

	for _, c := range []struct{ method, target string }{
		{http.MethodGet, commandsURL(stationA) + "/" + onB},
		{http.MethodPost, commandsURL(stationA) + "/" + onB + "/cancel"},
	} {
		if r := h.call("adminA", c.method, c.target, ""); r.code != http.StatusNotFound || errCode(t, r) != "command_not_found" {
			t.Errorf("%s %s: %d %s", c.method, c.target, r.code, r.body)
		}
	}
}

func TestCommandPermissions(t *testing.T) {
	h := newCommandsHarness(t)
	target := commandsURL(stationA)
	one := target + "/00000000-0000-4000-8000-000000000001"

	calls := []struct{ method, target, body string }{
		{http.MethodPost, target, `{"type":"reboot"}`},
		{http.MethodGet, target, ""},
		{http.MethodGet, one, ""},
		{http.MethodPost, one + "/cancel", ""},
	}
	for _, c := range calls {
		if r := h.call("farmerA", c.method, c.target, c.body); r.code != http.StatusForbidden || errCode(t, r) != "permission_denied" {
			t.Errorf("a farmer must not command (%s %s): %d %s", c.method, c.target, r.code, r.body)
		}
		for _, user := range []string{"farmerB", "developer", "stranger"} {
			if r := h.call(user, c.method, c.target, c.body); r.code != http.StatusNotFound || errCode(t, r) != "station_not_found" {
				t.Errorf("%s %s %s: %d %s, want 404 station_not_found", user, c.method, c.target, r.code, r.body)
			}
		}
		if r := h.call("", c.method, c.target, c.body); r.code != http.StatusUnauthorized {
			t.Errorf("%s %s without credentials: %d, want 401", c.method, c.target, r.code)
		}
	}

	if r := h.call("adminA", http.MethodPost, commandsURL(stationB), `{"type":"reboot"}`); r.code != http.StatusNotFound || errCode(t, r) != "station_not_found" {
		t.Errorf("a station admin must not command another station: %d %s", r.code, r.body)
	}
	if r := h.call("admin", http.MethodPost, target, `{"type":"reboot"}`); r.code != http.StatusCreated {
		t.Errorf("a platform admin may command any station: %d %s", r.code, r.body)
	}
	for _, station := range []string{"018f0000-0000-7000-8000-0000000000ee", "not-a-uuid"} {
		if r := h.call("admin", http.MethodGet, commandsURL(station), ""); r.code != http.StatusNotFound || errCode(t, r) != "station_not_found" {
			t.Errorf("GET %s: %d %s", commandsURL(station), r.code, r.body)
		}
	}
}

func TestNewCommandsValidation(t *testing.T) {
	h := newHarness(t)
	svc, err := commands.NewService(commands.Config{Store: commands.NewMemoryStore(), Stations: stations.NewMemoryRepository()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewCommands(nil, h.reader, nil); err == nil {
		t.Error("no commands service must be refused")
	}
	if _, err := NewCommands(svc, nil, nil); err == nil {
		t.Error("no reader must be refused")
	}
}

func bg() context.Context { return context.Background() }

func devicesID(s string) devices.DeviceID { return devices.DeviceID(s) }
