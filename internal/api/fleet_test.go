package api

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/fleet"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/stations"
)

type fleetHarness struct {
	t       *testing.T
	handler http.Handler
	clk     *clock.Fake
}

func newFleetHarness(t *testing.T) *fleetHarness {
	t.Helper()
	clk := clock.NewFake(testNow)
	svc, err := fleet.NewService(fleet.Deps{Stations: stations.NewMemoryRepository(), Devices: devices.NewMemoryRegistry(), Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	f, err := NewFleet(svc, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &fleetHarness{t: t, handler: fakeAuth(testUsers())(f.Routes()), clk: clk}
}

func (h *fleetHarness) call(user, method, target, body string) response {
	contentType := ""
	if body != "" {
		contentType = "application/json"
	}
	return serveJSON(h.handler, user, method, target, body, contentType)
}

func (h *fleetHarness) newStation(name, district string) string {
	h.t.Helper()
	body := fmt.Sprintf(`{"name":%q,"village":"Village","district":%q,"state":"Uttar Pradesh"}`, name, district)
	r := h.call("admin", http.MethodPost, "/v1/admin/stations", body)
	if r.code != http.StatusCreated {
		h.t.Fatalf("creating station %q: %d %s", name, r.code, r.body)
	}
	id, _ := decodeObject(h.t, r)["id"].(string)
	return id
}

func (h *fleetHarness) newDevice(id string) {
	h.t.Helper()
	r := h.call("admin", http.MethodPost, "/v1/admin/devices", `{"device_id":"`+id+`","simulated":true}`)
	if r.code != http.StatusCreated {
		h.t.Fatalf("registering device %s: %d %s", id, r.code, r.body)
	}
}

func TestFleetWorkflowThroughTheAPI(t *testing.T) {
	h := newFleetHarness(t)

	created := h.call("admin", http.MethodPost, "/v1/admin/devices", `{"device_id":"ESP32-S3-FLEET-0001","simulated":true}`)
	dev := decodeObject(t, created)
	if created.code != http.StatusCreated || dev["device_id"] != "ESP32-S3-FLEET-0001" || dev["simulated"] != true ||
		dev["revoked_at"] != nil || dev["created_at"] != "2026-12-06T10:00:00Z" {
		t.Fatalf("register device: %d %s", created.code, created.body)
	}
	if dup := h.call("admin", http.MethodPost, "/v1/admin/devices", `{"device_id":"ESP32-S3-FLEET-0001","simulated":true}`); dup.code != http.StatusConflict || errCode(t, dup) != "device_exists" {
		t.Fatalf("registering twice: %d %s", dup.code, dup.body)
	}
	h.newDevice("ESP32-S3-FLEET-0002")

	stationResp := h.call("admin", http.MethodPost, "/v1/admin/stations", `{"name":"Reoti","village":"Reoti","district":"Ballia","state":"Uttar Pradesh"}`)
	st := decodeObject(t, stationResp)
	stationID, _ := st["id"].(string)
	if stationResp.code != http.StatusCreated || st["code"] != "TANZILREOTI" || st["closed_at"] != nil || stationID == "" {
		t.Fatalf("create station: %d %s", stationResp.code, stationResp.body)
	}
	base := "/v1/admin/stations/" + stationID

	bound := h.call("admin", http.MethodPost, base+"/devices", `{"device_id":"ESP32-S3-FLEET-0001"}`)
	b := decodeObject(t, bound)
	if bound.code != http.StatusCreated || b["station_id"] != stationID || b["device_id"] != "ESP32-S3-FLEET-0001" ||
		b["from"] != "2026-12-06T10:00:00Z" || b["to"] != nil {
		t.Fatalf("bind: %d %s", bound.code, bound.body)
	}

	h.clk.Advance(time.Hour)
	replaced := h.call("admin", http.MethodPost, base+"/devices/replace", `{"device_id":"ESP32-S3-FLEET-0002"}`)
	r := decodeObject(t, replaced)
	if replaced.code != http.StatusOK || r["device_id"] != "ESP32-S3-FLEET-0002" || r["from"] != "2026-12-06T11:00:00Z" || r["to"] != nil {
		t.Fatalf("replace: %d %s", replaced.code, replaced.body)
	}

	history := h.call("admin", http.MethodGet, base+"/devices", "")
	list, _ := decodeObject(t, history)["items"].([]any)
	if history.code != http.StatusOK || len(list) != 2 {
		t.Fatalf("history: %d %s", history.code, history.body)
	}
	first, _ := list[0].(map[string]any)
	second, _ := list[1].(map[string]any)
	if first["device_id"] != "ESP32-S3-FLEET-0001" || first["to"] != "2026-12-06T11:00:00Z" || second["device_id"] != "ESP32-S3-FLEET-0002" || second["to"] != nil {
		t.Fatalf("the first device must end when the second starts: %s", history.body)
	}

	page1 := h.call("admin", http.MethodGet, "/v1/admin/devices?limit=1", "")
	cursor, _ := decodeObject(t, page1)["next_cursor"].(string)
	items1, _ := decodeObject(t, page1)["items"].([]any)
	if page1.code != http.StatusOK || len(items1) != 1 || cursor == "" {
		t.Fatalf("first page of devices: %d %s", page1.code, page1.body)
	}
	page2 := h.call("admin", http.MethodGet, "/v1/admin/devices?limit=1&cursor="+url.QueryEscape(cursor), "")
	items2, _ := decodeObject(t, page2)["items"].([]any)
	last, _ := items2[0].(map[string]any)
	if len(items2) != 1 || last["device_id"] != "ESP32-S3-FLEET-0002" || decodeObject(t, page2)["next_cursor"] != nil {
		t.Fatalf("second page of devices: %d %s", page2.code, page2.body)
	}

	got := h.call("admin", http.MethodGet, "/v1/admin/devices/ESP32-S3-FLEET-0001", "")
	if got.code != http.StatusOK || decodeObject(t, got)["revoked_at"] != nil {
		t.Fatalf("get device: %d %s", got.code, got.body)
	}
	revoked := h.call("admin", http.MethodPost, "/v1/admin/devices/ESP32-S3-FLEET-0001/revoke", "")
	if revoked.code != http.StatusOK || decodeObject(t, revoked)["revoked_at"] != "2026-12-06T11:00:00Z" {
		t.Fatalf("revoke: %d %s", revoked.code, revoked.body)
	}
	if again := h.call("admin", http.MethodPost, "/v1/admin/devices/ESP32-S3-FLEET-0001/revoke", ""); again.code != http.StatusOK {
		t.Fatalf("revoking twice: %d %s", again.code, again.body)
	}

	otherID := h.newStation("Sadar", "Ballia")
	refused := h.call("admin", http.MethodPost, "/v1/admin/stations/"+otherID+"/devices", `{"device_id":"ESP32-S3-FLEET-0001"}`)
	if refused.code != http.StatusConflict || errCode(t, refused) != "device_revoked" {
		t.Fatalf("binding a revoked device: %d %s", refused.code, refused.body)
	}

	h.clk.Advance(time.Minute)
	closed := h.call("admin", http.MethodPost, base+"/close", "")
	if closed.code != http.StatusOK || decodeObject(t, closed)["closed_at"] != "2026-12-06T11:01:00Z" {
		t.Fatalf("close: %d %s", closed.code, closed.body)
	}
	if again := h.call("admin", http.MethodPost, base+"/close", ""); again.code != http.StatusConflict || errCode(t, again) != "station_already_closed" {
		t.Fatalf("closing twice: %d %s", again.code, again.body)
	}
}

func TestFleetEndpointsLookNonexistentWithoutPermission(t *testing.T) {
	h := newFleetHarness(t)
	station := "018f0000-0000-7000-8000-00000000000a"

	calls := []struct{ method, target, body string }{
		{http.MethodPost, "/v1/admin/stations", `{"name":"Reoti","village":"V","district":"D","state":"S"}`},
		{http.MethodPost, "/v1/admin/stations/" + station + "/close", ""},
		{http.MethodGet, "/v1/admin/stations/" + station + "/devices", ""},
		{http.MethodPost, "/v1/admin/stations/" + station + "/devices", `{"device_id":"ESP32-S3-FLEET-0001"}`},
		{http.MethodPost, "/v1/admin/stations/" + station + "/devices/replace", `{"device_id":"ESP32-S3-FLEET-0001"}`},
		{http.MethodPost, "/v1/admin/devices", `{"device_id":"ESP32-S3-FLEET-0001","simulated":true}`},
		{http.MethodGet, "/v1/admin/devices", ""},
		{http.MethodGet, "/v1/admin/devices/ESP32-S3-FLEET-0001", ""},
		{http.MethodPost, "/v1/admin/devices/ESP32-S3-FLEET-0001/revoke", ""},
	}
	for _, user := range []string{"farmerA", "adminA", "developer", "stranger"} {
		for _, c := range calls {
			r := h.call(user, c.method, c.target, c.body)
			if r.code != http.StatusNotFound || errCode(t, r) != "route_not_found" {
				t.Errorf("%s %s %s: %d %s, want 404 route_not_found", user, c.method, c.target, r.code, r.body)
			}
		}
	}
	for _, c := range calls {
		if r := h.call("", c.method, c.target, c.body); r.code != http.StatusUnauthorized {
			t.Errorf("%s %s without credentials: %d, want 401", c.method, c.target, r.code)
		}
	}
	if r := h.call("admin", http.MethodGet, "/v1/admin/nothing", ""); r.code != http.StatusNotFound || errCode(t, r) != "route_not_found" {
		t.Errorf("an unknown route: %d %s", r.code, r.body)
	}
}

func TestRegisterDeviceValidation(t *testing.T) {
	h := newFleetHarness(t)

	tests := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"invalid ID", `{"device_id":"bad","simulated":true}`, 400, "device_id_invalid"},
		{"lower-case ID", `{"device_id":"esp32-s3-fleet-0001","simulated":true}`, 400, "device_id_invalid"},
		{"no ID", `{"simulated":true}`, 400, "device_id_invalid"},
		{"simulated missing", `{"device_id":"ESP32-S3-FLEET-0009"}`, 400, "simulated_required"},
		{"simulated is not a boolean", `{"device_id":"ESP32-S3-FLEET-0009","simulated":"yes"}`, 400, "body_invalid"},
		{"unknown field", `{"device_id":"ESP32-S3-FLEET-0009","simulated":true,"extra":1}`, 400, "body_invalid"},
		{"not JSON", `nope`, 400, "body_invalid"},
	}
	for _, tt := range tests {
		r := h.call("admin", http.MethodPost, "/v1/admin/devices", tt.body)
		if r.code != tt.status || errCode(t, r) != tt.code {
			t.Errorf("%s: %d %s, want %d/%s", tt.name, r.code, r.body, tt.status, tt.code)
		}
	}

	for _, target := range []string{"/v1/admin/devices/not-valid", "/v1/admin/devices/ESP32-S3-FLEET-0099"} {
		if r := h.call("admin", http.MethodGet, target, ""); r.code != http.StatusNotFound || errCode(t, r) != "device_not_found" {
			t.Errorf("GET %s: %d %s", target, r.code, r.body)
		}
	}
	if r := h.call("admin", http.MethodPost, "/v1/admin/devices/ESP32-S3-FLEET-0099/revoke", ""); r.code != http.StatusNotFound || errCode(t, r) != "device_not_found" {
		t.Errorf("revoking an unknown device: %d %s", r.code, r.body)
	}
	if r := h.call("admin", http.MethodGet, "/v1/admin/devices?limit=0", ""); r.code != http.StatusBadRequest || errCode(t, r) != "limit_invalid" {
		t.Errorf("limit 0: %d %s", r.code, r.body)
	}
	if r := h.call("admin", http.MethodGet, "/v1/admin/devices?cursor=garbage", ""); r.code != http.StatusBadRequest || errCode(t, r) != "cursor_invalid" {
		t.Errorf("a bad cursor: %d %s", r.code, r.body)
	}
}

func TestCreateStationValidation(t *testing.T) {
	h := newFleetHarness(t)

	tests := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"empty name", `{"name":"","village":"V","district":"D","state":"S"}`, 400, "station_name_invalid"},
		{"empty village", `{"name":"Reoti","village":"","district":"D","state":"S"}`, 400, "station_invalid"},
		{"name in another script without a code", `{"name":"रेवती","village":"V","district":"D","state":"S"}`, 400, "station_name_invalid"},
		{"code without the prefix", `{"name":"रेवती","village":"V","district":"D","state":"S","code":"REVATI01"}`, 400, "station_code_invalid"},
		{"unknown field", `{"name":"Reoti","village":"V","district":"D","state":"S","closed":true}`, 400, "body_invalid"},
	}
	for _, tt := range tests {
		r := h.call("admin", http.MethodPost, "/v1/admin/stations", tt.body)
		if r.code != tt.status || errCode(t, r) != tt.code {
			t.Errorf("%s: %d %s, want %d/%s", tt.name, r.code, r.body, tt.status, tt.code)
		}
	}

	ok := h.call("admin", http.MethodPost, "/v1/admin/stations", `{"name":"रेवती","village":"V","district":"D","state":"S","code":"TANZILREVATI"}`)
	if ok.code != http.StatusCreated || decodeObject(t, ok)["code"] != "TANZILREVATI" {
		t.Errorf("a name in another script with a code: %d %s", ok.code, ok.body)
	}

	h.newStation("Reoti", "Ballia")
	dup := h.call("admin", http.MethodPost, "/v1/admin/stations", `{"name":"Reoti","village":"V","district":"Mau","state":"Uttar Pradesh"}`)
	if dup.code != http.StatusConflict || errCode(t, dup) != "station_code_taken" {
		t.Errorf("a code that is taken: %d %s", dup.code, dup.body)
	}
}

func TestBindDeviceValidation(t *testing.T) {
	h := newFleetHarness(t)
	stationID := h.newStation("Reoti", "Ballia")
	h.newDevice("ESP32-S3-FLEET-0001")
	bind := "/v1/admin/stations/" + stationID + "/devices"

	tests := []struct {
		name   string
		target string
		body   string
		status int
		code   string
	}{
		{"unregistered device", bind, `{"device_id":"ESP32-S3-FLEET-0099"}`, 404, "device_not_registered"},
		{"invalid device ID", bind, `{"device_id":"bad"}`, 400, "device_id_invalid"},
		{"time that is not a timestamp", bind, `{"device_id":"ESP32-S3-FLEET-0001","from":"yesterday"}`, 400, "time_invalid"},
		{"time in the future", bind, `{"device_id":"ESP32-S3-FLEET-0001","from":"2026-12-06T11:00:00Z"}`, 400, "binding_in_future"},
		{"time before the station existed", bind, `{"device_id":"ESP32-S3-FLEET-0001","from":"2026-12-06T08:00:00Z"}`, 400, "binding_before_station"},
		{"unknown station", "/v1/admin/stations/018f0000-0000-7000-8000-0000000000ee/devices", `{"device_id":"ESP32-S3-FLEET-0001"}`, 404, "station_not_found"},
		{"station ID that is not a UUID", "/v1/admin/stations/not-a-uuid/devices", `{"device_id":"ESP32-S3-FLEET-0001"}`, 404, "station_not_found"},
		{"unknown field", bind, `{"device_id":"ESP32-S3-FLEET-0001","role":"x"}`, 400, "body_invalid"},
	}
	for _, tt := range tests {
		r := h.call("admin", http.MethodPost, tt.target, tt.body)
		if r.code != tt.status || errCode(t, r) != tt.code {
			t.Errorf("%s: %d %s, want %d/%s", tt.name, r.code, r.body, tt.status, tt.code)
		}
	}

	if r := h.call("admin", http.MethodPost, bind, `{"device_id":"ESP32-S3-FLEET-0001","from":"2026-12-06T10:00:00Z"}`); r.code != http.StatusCreated {
		t.Fatalf("a binding with an explicit time: %d %s", r.code, r.body)
	}

	replace := "/v1/admin/stations/" + stationID + "/devices/replace"
	if r := h.call("admin", http.MethodPost, replace, `{"device_id":"ESP32-S3-FLEET-0099"}`); r.code != http.StatusNotFound || errCode(t, r) != "device_not_registered" {
		t.Errorf("replacing with an unregistered device: %d %s", r.code, r.body)
	}
	if r := h.call("admin", http.MethodPost, replace, `{"device_id":"ESP32-S3-FLEET-0001","at":"nope"}`); r.code != http.StatusBadRequest || errCode(t, r) != "time_invalid" {
		t.Errorf("replace with a bad time: %d %s", r.code, r.body)
	}

	if r := h.call("admin", http.MethodGet, "/v1/admin/stations/018f0000-0000-7000-8000-0000000000ee/devices", ""); r.code != http.StatusNotFound || errCode(t, r) != "station_not_found" {
		t.Errorf("history of an unknown station: %d %s", r.code, r.body)
	}
	if r := h.call("admin", http.MethodPost, "/v1/admin/stations/not-a-uuid/close", ""); r.code != http.StatusNotFound || errCode(t, r) != "station_not_found" {
		t.Errorf("closing a station with a bad ID: %d %s", r.code, r.body)
	}
}

func TestNewFleetValidation(t *testing.T) {
	if _, err := NewFleet(nil, nil); err == nil {
		t.Fatal("a nil fleet service must be refused")
	}
}
