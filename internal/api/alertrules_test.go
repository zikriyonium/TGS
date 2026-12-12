package api

import (
	"net/http"
	"testing"

	"github.com/zikriyonium/TGS/internal/alerts"
)

type rulesHarness struct {
	t       *testing.T
	handler http.Handler
}

func newRulesHarness(t *testing.T) *rulesHarness {
	t.Helper()
	h := newHarness(t)
	ar, err := NewAlertRules(AlertRulesDeps{Reader: h.reader, Overrides: alerts.NewMemoryOverrides(), Clock: h.clk})
	if err != nil {
		t.Fatal(err)
	}
	return &rulesHarness{t: t, handler: fakeAuth(testUsers())(ar.Routes())}
}

func (h *rulesHarness) call(user, method, target, body string) response {
	contentType := ""
	if body != "" {
		contentType = "application/json"
	}
	return serveJSON(h.handler, user, method, target, body, contentType)
}

func (h *rulesHarness) items(user, station string) []any {
	h.t.Helper()
	r := h.call(user, http.MethodGet, "/v1/stations/"+station+"/alert-rules", "")
	if r.code != http.StatusOK {
		h.t.Fatalf("listing the rules of %s: %d %s", station, r.code, r.body)
	}
	list, _ := decodeObject(h.t, r)["items"].([]any)
	return list
}

func findRule(items []any, metric, direction string) map[string]any {
	for _, it := range items {
		m, _ := it.(map[string]any)
		if m["metric"] == metric && m["direction"] == direction {
			return m
		}
	}
	return nil
}

func limitsOf(rule map[string]any) map[string]float64 {
	out := make(map[string]float64)
	levels, _ := rule["levels"].([]any)
	for _, l := range levels {
		m, _ := l.(map[string]any)
		sev, _ := m["severity"].(string)
		limit, _ := m["limit"].(float64)
		out[sev] = limit
	}
	return out
}

func rulesURL(station, metric, direction string) string {
	return "/v1/stations/" + station + "/alert-rules/" + metric + "/" + direction
}

func TestListDefaultRules(t *testing.T) {
	h := newRulesHarness(t)

	list := h.items("farmerA", stationA)
	if len(list) != 4 {
		t.Fatalf("rules = %d, want the 4 defaults", len(list))
	}
	first, _ := list[0].(map[string]any)
	if first["metric"] != "battery_v" || first["direction"] != "below" {
		t.Fatalf("rules must be ordered by metric and direction: %v", first)
	}
	heat := findRule(list, "temperature_c", "above")
	if got := limitsOf(heat); got["critical"] != 45 || got["warning"] != 40 || heat["hysteresis"] != float64(1) || heat["custom"] != false || heat["disabled"] != false {
		t.Fatalf("heat rule = %v", heat)
	}
	levels, _ := heat["levels"].([]any)
	if firstLevel, _ := levels[0].(map[string]any); firstLevel["severity"] != "critical" {
		t.Fatalf("levels must go from the most serious: %v", levels)
	}
}

func TestStationAdminChangesAndResetsARule(t *testing.T) {
	h := newRulesHarness(t)
	target := rulesURL(stationA, "temperature_c", "above")

	r := h.call("adminA", http.MethodPut, target, `{"warning_limit":35}`)
	rule := decodeObject(t, r)
	if got := limitsOf(rule); r.code != http.StatusOK || got["warning"] != 35 || got["critical"] != 45 || rule["hysteresis"] != float64(1) || rule["custom"] != true {
		t.Fatalf("PUT: %d %s; the limits that are not given must stay as they are", r.code, r.body)
	}

	heat := findRule(h.items("farmerA", stationA), "temperature_c", "above")
	if got := limitsOf(heat); got["warning"] != 35 || heat["custom"] != true {
		t.Fatalf("the farmer must see the station's limit: %v", heat)
	}
	if other := findRule(h.items("admin", stationB), "temperature_c", "above"); limitsOf(other)["warning"] != 40 || other["custom"] != false {
		t.Fatalf("another station must keep the default: %v", other)
	}

	r = h.call("adminA", http.MethodPut, target, `{"hysteresis":3}`)
	if got := limitsOf(decodeObject(t, r)); r.code != http.StatusOK || got["warning"] != 40 {
		t.Fatalf("a new PUT replaces the earlier change, so the warning limit is the default again: %d %s", r.code, r.body)
	}

	del := h.call("adminA", http.MethodDelete, target, "")
	if del.code != http.StatusNoContent || len(del.body) != 0 {
		t.Fatalf("DELETE: %d %q", del.code, del.body)
	}
	if again := h.call("adminA", http.MethodDelete, target, ""); again.code != http.StatusNoContent {
		t.Fatalf("deleting twice: %d", again.code)
	}
	reset := findRule(h.items("adminA", stationA), "temperature_c", "above")
	if reset["custom"] != false || reset["hysteresis"] != float64(1) || limitsOf(reset)["warning"] != 40 {
		t.Fatalf("after a reset the default applies: %v", reset)
	}
}

func TestDisablingAndAddingRules(t *testing.T) {
	h := newRulesHarness(t)

	r := h.call("adminA", http.MethodPut, rulesURL(stationA, "battery_v", "below"), `{"disabled":true,"warning_limit":3.7}`)
	body := decodeObject(t, r)
	if levels, _ := body["levels"].([]any); r.code != http.StatusOK || body["disabled"] != true || len(levels) != 0 {
		t.Fatalf("disable: %d %s", r.code, r.body)
	}
	list := h.items("farmerA", stationA)
	if battery := findRule(list, "battery_v", "below"); battery["disabled"] != true || battery["custom"] != true {
		t.Fatalf("a disabled rule must be listed as disabled: %v", battery)
	}
	if len(list) != 4 {
		t.Fatalf("rules = %d, want 4 (3 active and the disabled one)", len(list))
	}

	added := h.call("adminA", http.MethodPut, rulesURL(stationA, "humidity_pct", "below"), `{"warning_limit":30}`)
	humidity := decodeObject(t, added)
	if got := limitsOf(humidity); added.code != http.StatusOK || len(got) != 1 || got["warning"] != 30 || humidity["hysteresis"] != float64(0) || humidity["custom"] != true {
		t.Fatalf("a new rule: %d %s", added.code, added.body)
	}
	if got := len(h.items("farmerA", stationA)); got != 5 {
		t.Fatalf("rules = %d, want 5", got)
	}

	if del := h.call("adminA", http.MethodDelete, rulesURL(stationA, "battery_v", "below"), ""); del.code != http.StatusNoContent {
		t.Fatalf("DELETE: %d", del.code)
	}
	if battery := findRule(h.items("farmerA", stationA), "battery_v", "below"); battery["disabled"] != false || battery["custom"] != false {
		t.Fatalf("deleting the override switches the default rule back on: %v", battery)
	}
}

func TestRuleValidation(t *testing.T) {
	h := newRulesHarness(t)
	heat := rulesURL(stationA, "temperature_c", "above")

	tests := []struct {
		name        string
		target      string
		body        string
		contentType string
		status      int
		code        string
	}{
		{"warning above the default critical limit", heat, `{"warning_limit":50}`, "application/json", 400, "alert_rule_invalid"},
		{"nothing given", heat, `{}`, "application/json", 400, "alert_rule_invalid"},
		{"limits in the wrong order", heat, `{"critical_limit":30,"warning_limit":35}`, "application/json", 400, "alert_rule_invalid"},
		{"negative hysteresis", heat, `{"hysteresis":-1}`, "application/json", 400, "alert_rule_invalid"},
		{"huge limit", heat, `{"warning_limit":1e12}`, "application/json", 400, "alert_rule_invalid"},
		{"a new rule with only a hysteresis", rulesURL(stationA, "humidity_pct", "below"), `{"hysteresis":2}`, "application/json", 400, "alert_rule_invalid"},
		{"unknown metric", rulesURL(stationA, "wind_kmh", "above"), `{"warning_limit":5}`, "application/json", 400, "alert_rule_invalid"},
		{"unknown direction", rulesURL(stationA, "temperature_c", "sideways"), `{"warning_limit":5}`, "application/json", 400, "alert_rule_invalid"},
		{"unknown field", heat, `{"warning_limit":35,"severity":"info"}`, "application/json", 400, "body_invalid"},
		{"not JSON", heat, `nope`, "application/json", 400, "body_invalid"},
		{"limit that is not a number", heat, `{"warning_limit":"high"}`, "application/json", 400, "body_invalid"},
		{"no content type", heat, `{"warning_limit":35}`, "", 400, "content_type_invalid"},
	}
	for _, tt := range tests {
		r := serveJSON(h.handler, "adminA", http.MethodPut, tt.target, tt.body, tt.contentType)
		if r.code != tt.status || errCode(t, r) != tt.code {
			t.Errorf("%s: %d %s, want %d/%s", tt.name, r.code, r.body, tt.status, tt.code)
		}
	}

	if r := h.call("adminA", http.MethodDelete, rulesURL(stationA, "wind_kmh", "above"), ""); r.code != http.StatusBadRequest || errCode(t, r) != "alert_rule_invalid" {
		t.Errorf("deleting an unknown metric: %d %s", r.code, r.body)
	}
	if heatNow := findRule(h.items("adminA", stationA), "temperature_c", "above"); heatNow["custom"] != false {
		t.Fatalf("a refused change must not change anything: %v", heatNow)
	}
}

func TestRulePermissions(t *testing.T) {
	h := newRulesHarness(t)
	heat := rulesURL(stationA, "temperature_c", "above")
	list := "/v1/stations/" + stationA + "/alert-rules"

	if r := h.call("farmerA", http.MethodGet, list, ""); r.code != http.StatusOK {
		t.Fatalf("a farmer may read the rules: %d %s", r.code, r.body)
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		body := ""
		if method == http.MethodPut {
			body = `{"warning_limit":35}`
		}
		r := h.call("farmerA", method, heat, body)
		if r.code != http.StatusForbidden || errCode(t, r) != "permission_denied" {
			t.Errorf("a farmer must not change rules (%s): %d %s", method, r.code, r.body)
		}
	}

	for _, user := range []string{"farmerB", "developer", "stranger"} {
		for _, c := range []struct{ method, target, body string }{
			{http.MethodGet, list, ""},
			{http.MethodPut, heat, `{"warning_limit":35}`},
			{http.MethodDelete, heat, ""},
		} {
			r := h.call(user, c.method, c.target, c.body)
			if r.code != http.StatusNotFound || errCode(t, r) != "station_not_found" {
				t.Errorf("%s %s %s: %d %s, want 404 station_not_found", user, c.method, c.target, r.code, r.body)
			}
		}
	}

	if r := h.call("admin", http.MethodPut, heat, `{"warning_limit":35}`); r.code != http.StatusOK {
		t.Fatalf("a platform admin may change any station: %d %s", r.code, r.body)
	}
	if r := h.call("", http.MethodGet, list, ""); r.code != http.StatusUnauthorized {
		t.Fatalf("without credentials: %d, want 401", r.code)
	}

	for _, target := range []string{
		"/v1/stations/018f0000-0000-7000-8000-0000000000ee/alert-rules",
		"/v1/stations/not-a-uuid/alert-rules",
	} {
		if r := h.call("admin", http.MethodGet, target, ""); r.code != http.StatusNotFound || errCode(t, r) != "station_not_found" {
			t.Errorf("GET %s: %d %s", target, r.code, r.body)
		}
	}
	if r := h.call("admin", http.MethodGet, "/v1/nothing", ""); r.code != http.StatusNotFound || errCode(t, r) != "route_not_found" {
		t.Errorf("an unknown route: %d %s", r.code, r.body)
	}
}

func TestNewAlertRulesValidation(t *testing.T) {
	h := newHarness(t)
	if _, err := NewAlertRules(AlertRulesDeps{Overrides: alerts.NewMemoryOverrides()}); err == nil {
		t.Error("no reader must be refused")
	}
	if _, err := NewAlertRules(AlertRulesDeps{Reader: h.reader}); err == nil {
		t.Error("no override store must be refused")
	}
	bad := []alerts.Rule{{Metric: "wind_kmh", Direction: alerts.Below, Levels: []alerts.Level{{Severity: alerts.SeverityWarning, Limit: 1}}}}
	if _, err := NewAlertRules(AlertRulesDeps{Reader: h.reader, Overrides: alerts.NewMemoryOverrides(), Base: bad}); err == nil {
		t.Error("invalid default rules must be refused")
	}
}
