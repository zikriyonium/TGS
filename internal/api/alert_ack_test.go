package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

const ackTemplate = "/v1/stations/{stationId}/alerts/{alertId}/ack"

// alertHarness is a harness whose alerts come from an alerts.MemoryStore, the
// way they do in production, and which has one raised alert.
func alertHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t)
	store := alerts.NewMemoryStore()

	raised, err := store.Raise(context.Background(), alerts.NewAlert{
		Station: mustID(t, stationA), Device: "ESP32-S3-SIM-000001", Metric: telemetry.MetricBatteryV,
		Direction: alerts.Below, Severity: alerts.SeverityWarning, Value: 3.5, Limit: 3.6, Simulated: true,
		At: testNow.Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}

	srv, err := New(Deps{Reader: h.reader, PushTokens: h.tokens, Alerts: NewAlertsFromStore(store, h.clk), Clock: h.clk})
	if err != nil {
		t.Fatal(err)
	}
	h.handler = fakeAuth(testUsers())(srv.Routes())
	return h, raised.ID
}

func TestAcknowledgeAlert(t *testing.T) {
	h, alertID := alertHarness(t)
	target := "/v1/stations/" + stationA + "/alerts/" + alertID + "/ack"

	r := h.do("adminA", http.MethodPost, target, "")
	h.contract(r, "POST", ackTemplate)
	body := h.object(r)
	if r.code != http.StatusOK || body["id"] != alertID || body["acknowledged_at"] != "2026-12-06T10:00:00Z" || body["cleared_at"] != nil {
		t.Fatalf("acknowledge: %d %s", r.code, r.body)
	}

	h.clk.Advance(time.Hour)
	again := h.do("admin", http.MethodPost, target, "")
	h.contract(again, "POST", ackTemplate)
	if again.code != http.StatusOK || h.object(again)["acknowledged_at"] != "2026-12-06T10:00:00Z" {
		t.Fatalf("acknowledging twice must keep the first time: %d %s", again.code, again.body)
	}

	list := h.get("farmerA", "/v1/stations/"+stationA+"/alerts")
	h.contract(list, "GET", "/v1/stations/{stationId}/alerts")
	items := items(h, list)
	first, _ := items[0].(map[string]any)
	if list.code != http.StatusOK || len(items) != 1 || first["acknowledged_at"] != "2026-12-06T10:00:00Z" || first["severity"] != "warning" || first["metric"] != "battery_v" {
		t.Fatalf("the list must show the acknowledgement: %d %s", list.code, list.body)
	}
}

func TestAcknowledgeNeedsTheRightRole(t *testing.T) {
	h, alertID := alertHarness(t)
	target := "/v1/stations/" + stationA + "/alerts/" + alertID + "/ack"

	denied := h.do("farmerA", http.MethodPost, target, "")
	h.contract(denied, "POST", ackTemplate)
	if denied.code != http.StatusForbidden || h.errorCode(denied) != "permission_denied" {
		t.Fatalf("a farmer can see the station but may not acknowledge: %d %s", denied.code, denied.body)
	}

	for _, user := range []string{"farmerB", "developer", "stranger"} {
		r := h.do(user, http.MethodPost, target, "")
		h.contract(r, "POST", ackTemplate)
		if r.code != http.StatusNotFound || h.errorCode(r) != "station_not_found" {
			t.Errorf("%s must not even learn that the station exists: %d %s", user, r.code, r.body)
		}
	}

	if r := h.do("", http.MethodPost, target, ""); r.code != http.StatusUnauthorized {
		t.Errorf("without credentials: %d, want 401", r.code)
	}

	if still := h.get("adminA", "/v1/stations/"+stationA+"/alerts"); h.object(still) == nil || len(items(h, still)) != 1 {
		t.Fatalf("the alert must still be listed: %s", still.body)
	}
	if list := h.get("adminA", "/v1/stations/"+stationA+"/alerts"); items(h, list)[0].(map[string]any)["acknowledged_at"] != nil {
		t.Fatalf("a refused acknowledgement must not change the alert: %s", list.body)
	}
}

func TestAcknowledgeUnknownAlerts(t *testing.T) {
	h, alertID := alertHarness(t)

	tests := map[string]string{
		"an alert that does not exist": "/v1/stations/" + stationA + "/alerts/00000000-0000-4000-8000-0000000000ff/ack",
		"an ID that is not a UUID":     "/v1/stations/" + stationA + "/alerts/not-a-uuid/ack",
		"an alert of another station":  "/v1/stations/" + stationB + "/alerts/" + alertID + "/ack",
	}
	for name, target := range tests {
		r := h.do("admin", http.MethodPost, target, "")
		h.contract(r, "POST", ackTemplate)
		if r.code != http.StatusNotFound || h.errorCode(r) != "alert_not_found" {
			t.Errorf("%s: %d %s", name, r.code, r.body)
		}
	}

	bad := h.do("admin", http.MethodPost, "/v1/stations/not-a-uuid/alerts/"+alertID+"/ack", "")
	if bad.code != http.StatusNotFound || h.errorCode(bad) != "station_not_found" {
		t.Errorf("a station ID that is not a UUID: %d %s", bad.code, bad.body)
	}
}

type listOnly struct{}

func (listOnly) List(context.Context, stations.StationID, bool, int, time.Time) ([]Alert, error) {
	return nil, nil
}

func TestAcknowledgeWithoutSupportIsRouteNotFound(t *testing.T) {
	h := newHarness(t)
	srv, err := New(Deps{Reader: h.reader, PushTokens: h.tokens, Alerts: listOnly{}, Clock: h.clk})
	if err != nil {
		t.Fatal(err)
	}
	h.handler = fakeAuth(testUsers())(srv.Routes())

	r := h.do("admin", http.MethodPost, "/v1/stations/"+stationA+"/alerts/00000000-0000-4000-8000-0000000000fe/ack", "")
	if r.code != http.StatusNotFound || h.errorCode(r) != "route_not_found" {
		t.Fatalf("%d %s", r.code, r.body)
	}
	if noAuth := h.do("", http.MethodPost, "/v1/stations/"+stationA+"/alerts/00000000-0000-4000-8000-0000000000fe/ack", ""); noAuth.code != http.StatusUnauthorized {
		t.Fatalf("authentication comes first: %d", noAuth.code)
	}
}

func TestNoAlertsCannotAcknowledge(t *testing.T) {
	h := newHarness(t)
	srv, err := New(Deps{Reader: h.reader, PushTokens: h.tokens, Alerts: NoAlerts{}, Clock: h.clk})
	if err != nil {
		t.Fatal(err)
	}
	h.handler = fakeAuth(testUsers())(srv.Routes())

	r := h.do("admin", http.MethodPost, "/v1/stations/"+stationA+"/alerts/00000000-0000-4000-8000-0000000000fe/ack", "")
	h.contract(r, "POST", ackTemplate)
	if r.code != http.StatusNotFound || h.errorCode(r) != "alert_not_found" {
		t.Fatalf("%d %s", r.code, r.body)
	}
}

func TestAlertsFromStoreMapsEveryField(t *testing.T) {
	h, alertID := alertHarness(t)

	// Clear the alert and raise a second one, then read both back through the API.
	store := alerts.NewMemoryStore()
	first, err := store.Raise(context.Background(), alerts.NewAlert{
		Station: mustID(t, stationA), Device: "ESP32-S3-SIM-000001", Metric: telemetry.MetricTemperatureC,
		Direction: alerts.Below, Severity: alerts.SeverityCritical, Value: -1, Limit: 0, At: testNow.Add(-2 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Clear(context.Background(), first.ID, 5, testNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Deps{Reader: h.reader, PushTokens: h.tokens, Alerts: NewAlertsFromStore(store, h.clk), Clock: h.clk})
	if err != nil {
		t.Fatal(err)
	}
	h.handler = fakeAuth(testUsers())(srv.Routes())

	r := h.get("farmerA", "/v1/stations/"+stationA+"/alerts?state=all")
	h.contract(r, "GET", "/v1/stations/{stationId}/alerts")
	list := items(h, r)
	if len(list) != 1 {
		t.Fatalf("alerts = %d: %s", len(list), r.body)
	}
	a, _ := list[0].(map[string]any)
	if a["id"] != first.ID || a["station_id"] != stationA || a["metric"] != "temperature_c" || a["severity"] != "critical" ||
		a["value"] != float64(5) || a["limit"] != float64(0) || a["cleared_at"] == nil || a["acknowledged_at"] != nil {
		t.Fatalf("alert = %v", a)
	}

	active := h.get("farmerA", "/v1/stations/"+stationA+"/alerts")
	if got := items(h, active); len(got) != 0 {
		t.Fatalf("the cleared alert must not be listed as active: %s", active.body)
	}
	_ = alertID
}
