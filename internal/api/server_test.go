package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

const stationA = "018f0000-0000-7000-8000-00000000000a"

const stationB = "018f0000-0000-7000-8000-00000000000b"

const stationC = "018f0000-0000-7000-8000-00000000000c"

var testNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

// historyStart is 06:00 IST, an IST hour boundary.
var historyStart = time.Date(2026, 12, 6, 0, 30, 0, 0, time.UTC)

type harness struct {
	t       *testing.T
	handler http.Handler
	doc     map[string]any
	reader  *MemoryReader
	tokens  *MemoryPushTokens
	alerts  *MemoryAlerts
	clk     *clock.Fake
}

type response struct {
	code   int
	body   []byte
	header http.Header
}

func mustID(t *testing.T, s string) stations.StationID {
	t.Helper()
	id, err := stations.ParseStationID(s)
	if err != nil {
		t.Fatalf("ParseStationID(%q) error = %v", s, err)
	}
	return id
}

func principal(id string, role authz.Role, scope authz.Scope) authz.Principal {
	return authz.Principal{ID: id, Assignments: []authz.Assignment{{Role: role, Scope: scope}}}
}

func testUsers() map[string]authz.Principal {
	users := make(map[string]authz.Principal)
	users["admin"] = principal("admin", authz.RolePlatformAdmin, authz.Global())
	users["adminA"] = principal("adminA", authz.RoleStationAdmin, authz.Station(stationA))
	users["farmerA"] = principal("farmerA", authz.RoleFarmer, authz.Station(stationA))
	users["farmerB"] = principal("farmerB", authz.RoleFarmer, authz.Station(stationB))
	users["developer"] = principal("developer", authz.RoleDeveloper, authz.Global())
	users["stranger"] = authz.Principal{ID: "stranger"}
	return users
}

// fakeAuth stands in for token verification: the X-Test-User header picks the
// principal.
func fakeAuth(users map[string]authz.Principal) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := users[r.Header.Get("X-Test-User")]
			if !ok {
				w.Header().Set("WWW-Authenticate", "Bearer")
				httpx.WriteError(w, apperr.New(apperr.KindUnauthenticated, "unauthenticated", "authentication required"))
				return
			}
			next.ServeHTTP(w, r.WithContext(identity.ContextWithPrincipal(r.Context(), p, identity.Claims{Subject: p.ID})))
		})
	}
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	clk := clock.NewFake(testNow)
	reader := NewMemoryReader()
	for _, spec := range [][2]string{{stationA, "TANZILAAAA"}, {stationB, "TANZILBBBB"}, {stationC, "TANZILCCCC"}} {
		reader.AddStation(stations.Station{
			ID:        mustID(t, spec[0]),
			Code:      stations.StationCode(spec[1]),
			Name:      spec[1][6:],
			Village:   "Village " + spec[1][6:],
			District:  "Ballia",
			State:     "Uttar Pradesh",
			CreatedAt: testNow.Add(-72 * time.Hour),
		})
	}

	latestA := telemetry.Sample{
		Key:                telemetry.RecordKey{Device: "ESP32-S3-SIM-000001", Boot: 2, Seq: 77},
		DeviceTime:         testNow.Add(-13 * time.Second),
		ReceivedAt:         testNow.Add(-12 * time.Second),
		ClockSynced:        true,
		CalibrationVersion: 2,
		Simulated:          true,
		Values: map[telemetry.Metric]float64{
			telemetry.MetricTemperatureC: 27.5,
			telemetry.MetricHumidityPct:  68,
			telemetry.MetricBatteryV:     3.5,
		},
		Faulted: map[telemetry.Metric]bool{telemetry.MetricSoilMoisturePct: true},
	}
	reader.SetLatest(mustID(t, stationA), latestA)
	reader.SetCompleteness(mustID(t, stationA), 0.97)

	latestB := latestA
	latestB.ReceivedAt = testNow.Add(-5 * time.Minute)
	latestB.Faulted = nil
	reader.SetLatest(mustID(t, stationB), latestB)

	var aggs []telemetry.Aggregate
	for i := 0; i < 3; i++ {
		start := historyStart.Add(time.Duration(i) * time.Hour)
		aggs = append(aggs, telemetry.Aggregate{
			Device:              "ESP32-S3-SIM-000001",
			Start:               start,
			End:                 start.Add(time.Hour),
			SampleCount:         240,
			ExpectedCount:       240,
			Completeness:        1,
			Simulated:           true,
			CalibrationVersions: []uint32{2},
			Metrics: map[telemetry.Metric]telemetry.MetricStats{
				telemetry.MetricTemperatureC: {Count: 240, Min: 26, Max: 29, Mean: 27.5},
			},
		})
	}
	reader.SetHistory(mustID(t, stationA), timeseries.GranularityHour, aggs)

	tokens := NewMemoryPushTokens()
	alerts := &MemoryAlerts{}
	cleared := testNow.Add(-30 * time.Minute)
	alerts.Add(Alert{ID: "00000000-0000-4000-8000-000000000a01", StationID: stationA, Metric: telemetry.MetricBatteryV, Value: 3.5, Limit: 3.6, Severity: "warning", RaisedAt: testNow.Add(-time.Hour)})
	alerts.Add(Alert{ID: "00000000-0000-4000-8000-000000000a02", StationID: stationA, Metric: telemetry.MetricTemperatureC, Value: 3, Limit: 4, Severity: "critical", RaisedAt: testNow.Add(-2 * time.Hour), ClearedAt: &cleared})

	srv, err := New(Deps{Reader: reader, PushTokens: tokens, Alerts: alerts, Clock: clk})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return &harness{
		t:       t,
		handler: fakeAuth(testUsers())(srv.Routes()),
		doc:     loadSpec(t),
		reader:  reader,
		tokens:  tokens,
		alerts:  alerts,
		clk:     clk,
	}
}

func (h *harness) doRaw(user, method, target, body, contentType string) response {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if user != "" {
		req.Header.Set("X-Test-User", user)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return response{code: rec.Code, body: rec.Body.Bytes(), header: rec.Header()}
}

func (h *harness) do(user, method, target, body string) response {
	contentType := ""
	if body != "" {
		contentType = "application/json"
	}
	return h.doRaw(user, method, target, body, contentType)
}

func (h *harness) get(user, target string) response {
	return h.do(user, http.MethodGet, target, "")
}

// contract checks that a response matches what the OpenAPI contract promises
// for that operation and status.
func (h *harness) contract(r response, method, template string) {
	h.t.Helper()
	schema, hasBody, found := responseSchema(h.doc, method, template, r.code)
	if !found {
		h.t.Errorf("%s %s: the contract does not list status %d", method, template, r.code)
		return
	}
	if !hasBody {
		if len(r.body) != 0 {
			h.t.Errorf("%s %s: status %d must have no body, got %q", method, template, r.code, r.body)
		}
		return
	}
	var v any
	if err := json.Unmarshal(r.body, &v); err != nil {
		h.t.Errorf("%s %s: body is not JSON: %q", method, template, r.body)
		return
	}
	var problems []string
	validateSchema(h.doc, schema, v, "$", &problems)
	if len(problems) > 0 {
		h.t.Errorf("%s %s: response breaks the contract: %s\nbody: %s", method, template, strings.Join(problems, "; "), r.body)
	}
}

func (h *harness) object(r response) map[string]any {
	h.t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.body, &m); err != nil {
		h.t.Fatalf("body is not a JSON object: %q", r.body)
	}
	return m
}

func (h *harness) errorCode(r response) string {
	h.t.Helper()
	detail, _ := h.object(r)["error"].(map[string]any)
	code, _ := detail["code"].(string)
	return code
}

func items(h *harness, r response) []any {
	h.t.Helper()
	list, _ := h.object(r)["items"].([]any)
	return list
}

func codesOf(list []any) []string {
	var out []string
	for _, item := range list {
		m, _ := item.(map[string]any)
		code, _ := m["code"].(string)
		out = append(out, code)
	}
	return out
}

func TestGetMe(t *testing.T) {
	h := newHarness(t)

	r := h.get("farmerA", "/v1/me")
	h.contract(r, "GET", "/v1/me")
	me := h.object(r)
	assignments, _ := me["assignments"].([]any)
	first, _ := assignments[0].(map[string]any)
	if r.code != 200 || me["subject"] != "farmerA" || len(assignments) != 1 || first["role"] != "farmer" || first["station_id"] != stationA {
		t.Fatalf("farmer: %d %s", r.code, r.body)
	}

	r = h.get("admin", "/v1/me")
	h.contract(r, "GET", "/v1/me")
	assignments, _ = h.object(r)["assignments"].([]any)
	first, _ = assignments[0].(map[string]any)
	if first["role"] != "platform_admin" || first["station_id"] != nil {
		t.Fatalf("a global role has no station: %s", r.body)
	}
}

func TestListStationsShowsOnlyWhatTheCallerMaySee(t *testing.T) {
	h := newHarness(t)

	for user, want := range map[string][]string{
		"admin":     {"TANZILAAAA", "TANZILBBBB", "TANZILCCCC"},
		"adminA":    {"TANZILAAAA"},
		"farmerB":   {"TANZILBBBB"},
		"stranger":  nil,
		"developer": nil,
	} {
		r := h.get(user, "/v1/stations")
		h.contract(r, "GET", "/v1/stations")
		got := codesOf(items(h, r))
		if r.code != 200 || strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s sees %v (status %d), want %v", user, got, r.code, want)
		}
		if h.object(r)["next_cursor"] != nil {
			t.Errorf("%s: the only page must have a null cursor", user)
		}
	}
}

func TestListStationsPagination(t *testing.T) {
	h := newHarness(t)

	first := h.get("admin", "/v1/stations?limit=2")
	h.contract(first, "GET", "/v1/stations")
	cursor, _ := h.object(first)["next_cursor"].(string)
	if got := codesOf(items(h, first)); strings.Join(got, ",") != "TANZILAAAA,TANZILBBBB" || cursor == "" {
		t.Fatalf("first page = %v, cursor = %q", got, cursor)
	}

	second := h.get("admin", "/v1/stations?limit=2&cursor="+url.QueryEscape(cursor))
	h.contract(second, "GET", "/v1/stations")
	if got := codesOf(items(h, second)); strings.Join(got, ",") != "TANZILCCCC" || h.object(second)["next_cursor"] != nil {
		t.Fatalf("second page = %v, body = %s", got, second.body)
	}
}

func TestListStationsRejectsBadParameters(t *testing.T) {
	h := newHarness(t)

	for _, q := range []string{"limit=0", "limit=501", "limit=abc", "limit=-1"} {
		r := h.get("admin", "/v1/stations?"+q)
		h.contract(r, "GET", "/v1/stations")
		if r.code != 400 || h.errorCode(r) != "limit_invalid" {
			t.Errorf("%s: %d %s", q, r.code, r.body)
		}
	}

	historyCursor := encodeCursor("history", "2026-12-06T00:30:00Z")
	for _, c := range []string{"garbage", historyCursor} {
		r := h.get("admin", "/v1/stations?cursor="+url.QueryEscape(c))
		h.contract(r, "GET", "/v1/stations")
		if r.code != 400 || h.errorCode(r) != "cursor_invalid" {
			t.Errorf("cursor %q: %d %s", c, r.code, r.body)
		}
	}
}

func TestGetStation(t *testing.T) {
	h := newHarness(t)

	r := h.get("farmerA", "/v1/stations/"+stationA)
	h.contract(r, "GET", "/v1/stations/{stationId}")
	st := h.object(r)
	if r.code != 200 || st["code"] != "TANZILAAAA" || st["id"] != stationA || st["closed_at"] != nil {
		t.Fatalf("%d %s", r.code, r.body)
	}

	notFound := map[string]string{
		"a station the caller may not see": "/v1/stations/" + stationB,
		"a station that does not exist":    "/v1/stations/018f0000-0000-7000-8000-0000000000ee",
		"an ID that is not a UUID":         "/v1/stations/not-a-uuid",
	}
	for name, target := range notFound {
		r := h.get("farmerA", target)
		h.contract(r, "GET", "/v1/stations/{stationId}")
		if r.code != 404 || h.errorCode(r) != "station_not_found" {
			t.Errorf("%s: %d %s", name, r.code, r.body)
		}
	}

	a := h.get("farmerA", "/v1/stations/"+stationB)
	b := h.get("farmerA", "/v1/stations/018f0000-0000-7000-8000-0000000000ee")
	if string(a.body) != string(b.body) {
		t.Fatalf("a hidden station must look exactly like a missing one:\n%s\n%s", a.body, b.body)
	}
}

func TestLatestReading(t *testing.T) {
	h := newHarness(t)

	r := h.get("farmerA", "/v1/stations/"+stationA+"/latest")
	h.contract(r, "GET", "/v1/stations/{stationId}/latest")
	m := h.object(r)
	values, _ := m["values"].(map[string]any)
	faulted, _ := m["faulted"].([]any)
	if r.code != 200 || m["age_seconds"] != float64(12) || m["simulated"] != true || m["clock_synced"] != true ||
		m["calibration_version"] != float64(2) || values["temperature_c"] != 27.5 || values["battery_v"] != 3.5 ||
		len(values) != 3 || len(faulted) != 1 || faulted[0] != "soil_moisture_pct" {
		t.Fatalf("%d %s", r.code, r.body)
	}

	r = h.get("admin", "/v1/stations/"+stationC+"/latest")
	h.contract(r, "GET", "/v1/stations/{stationId}/latest")
	if r.code != 404 || h.errorCode(r) != "reading_not_found" {
		t.Fatalf("a station that has not reported: %d %s", r.code, r.body)
	}

	for _, user := range []string{"farmerB", "developer", "stranger"} {
		r := h.get(user, "/v1/stations/"+stationA+"/latest")
		h.contract(r, "GET", "/v1/stations/{stationId}/latest")
		if r.code != 404 || h.errorCode(r) != "station_not_found" {
			t.Errorf("%s must not see station A's readings: %d %s", user, r.code, r.body)
		}
	}
}

func TestLatestReadingAgeNeverGoesNegative(t *testing.T) {
	h := newHarness(t)
	h.clk.Set(testNow.Add(-time.Hour))

	r := h.get("farmerA", "/v1/stations/"+stationA+"/latest")
	h.contract(r, "GET", "/v1/stations/{stationId}/latest")
	if h.object(r)["age_seconds"] != float64(0) {
		t.Fatalf("age = %v, want 0 when the clock is behind the reading", h.object(r)["age_seconds"])
	}
}

func TestStationHealth(t *testing.T) {
	h := newHarness(t)

	r := h.get("farmerA", "/v1/stations/"+stationA+"/health")
	h.contract(r, "GET", "/v1/stations/{stationId}/health")
	m := h.object(r)
	if r.code != 200 || m["status"] != "online" || m["battery_v"] != 3.5 || m["completeness_24h"] != 0.97 ||
		m["simulated"] != true || m["last_seen_at"] != "2026-12-06T09:59:48Z" {
		t.Fatalf("online station: %d %s", r.code, r.body)
	}

	r = h.get("farmerB", "/v1/stations/"+stationB+"/health")
	h.contract(r, "GET", "/v1/stations/{stationId}/health")
	m = h.object(r)
	if m["status"] != "stale" || m["completeness_24h"] != nil {
		t.Fatalf("stale station: %s", r.body)
	}

	r = h.get("admin", "/v1/stations/"+stationC+"/health")
	h.contract(r, "GET", "/v1/stations/{stationId}/health")
	m = h.object(r)
	faulted, _ := m["faulted_metrics"].([]any)
	if r.code != 200 || m["status"] != "offline" || m["last_seen_at"] != nil || m["battery_v"] != nil ||
		m["simulated"] != false || len(faulted) != 0 {
		t.Fatalf("station that never reported: %d %s", r.code, r.body)
	}

	h.clk.Advance(time.Hour)
	r = h.get("farmerA", "/v1/stations/"+stationA+"/health")
	if h.object(r)["status"] != "offline" {
		t.Fatalf("an hour without data must be offline: %s", r.body)
	}

	r = h.get("stranger", "/v1/stations/"+stationA+"/health")
	h.contract(r, "GET", "/v1/stations/{stationId}/health")
	if r.code != 404 {
		t.Fatalf("a stranger must get 404: %d", r.code)
	}
}

func historyURL(station string, extra string) string {
	return "/v1/stations/" + station + "/history?granularity=hour&from=2026-12-06T00:30:00Z&to=2026-12-06T03:30:00Z" + extra
}

func TestHistory(t *testing.T) {
	h := newHarness(t)
	const template = "/v1/stations/{stationId}/history"

	r := h.get("farmerA", historyURL(stationA, ""))
	h.contract(r, "GET", template)
	list := items(h, r)
	first, _ := list[0].(map[string]any)
	metrics, _ := first["metrics"].(map[string]any)
	temperature, _ := metrics["temperature_c"].(map[string]any)
	if r.code != 200 || len(list) != 3 || first["window_start"] != "2026-12-06T00:30:00Z" ||
		first["sample_count"] != float64(240) || first["partial"] != false || temperature["mean"] != 27.5 {
		t.Fatalf("%d %s", r.code, r.body)
	}

	page1 := h.get("farmerA", historyURL(stationA, "&limit=2"))
	h.contract(page1, "GET", template)
	cursor, _ := h.object(page1)["next_cursor"].(string)
	if len(items(h, page1)) != 2 || cursor == "" {
		t.Fatalf("first page: %s", page1.body)
	}
	page2 := h.get("farmerA", historyURL(stationA, "&limit=2&cursor="+url.QueryEscape(cursor)))
	h.contract(page2, "GET", template)
	rest := items(h, page2)
	last, _ := rest[0].(map[string]any)
	if len(rest) != 1 || last["window_start"] != "2026-12-06T02:30:00Z" || h.object(page2)["next_cursor"] != nil {
		t.Fatalf("second page: %s", page2.body)
	}

	empty := h.get("farmerA", "/v1/stations/"+stationA+"/history?granularity=day&from=2026-12-05T18:30:00Z&to=2026-12-06T18:30:00Z")
	h.contract(empty, "GET", template)
	if len(items(h, empty)) != 0 {
		t.Fatalf("no daily aggregates exist: %s", empty.body)
	}

	hidden := h.get("farmerB", historyURL(stationA, ""))
	h.contract(hidden, "GET", template)
	if hidden.code != 404 {
		t.Fatalf("farmer B must not read station A: %d", hidden.code)
	}
}

func TestHistoryRejectsBadParameters(t *testing.T) {
	h := newHarness(t)
	base := "/v1/stations/" + stationA + "/history"

	tests := []struct {
		name  string
		query string
		code  string
	}{
		{"no granularity", "?from=2026-12-06T00:30:00Z&to=2026-12-06T03:30:00Z", "granularity_invalid"},
		{"unknown granularity", "?granularity=week&from=2026-12-06T00:30:00Z&to=2026-12-06T03:30:00Z", "granularity_invalid"},
		{"no from", "?granularity=hour&to=2026-12-06T03:30:00Z", "time_invalid"},
		{"no to", "?granularity=hour&from=2026-12-06T00:30:00Z", "time_invalid"},
		{"from is not a time", "?granularity=hour&from=yesterday&to=2026-12-06T03:30:00Z", "time_invalid"},
		{"to before from", "?granularity=hour&from=2026-12-06T03:30:00Z&to=2026-12-06T00:30:00Z", "time_range_invalid"},
		{"to equals from", "?granularity=hour&from=2026-12-06T03:30:00Z&to=2026-12-06T03:30:00Z", "time_range_invalid"},
		{"hour range above 31 days", "?granularity=hour&from=2026-10-01T00:00:00Z&to=2026-11-05T00:00:00Z", "range_too_large"},
		{"day range above 366 days", "?granularity=day&from=2025-01-01T00:00:00Z&to=2026-12-01T00:00:00Z", "range_too_large"},
		{"bad limit", "?granularity=hour&from=2026-12-06T00:30:00Z&to=2026-12-06T03:30:00Z&limit=0", "limit_invalid"},
		{"bad cursor", "?granularity=hour&from=2026-12-06T00:30:00Z&to=2026-12-06T03:30:00Z&cursor=garbage", "cursor_invalid"},
	}
	for _, tt := range tests {
		r := h.get("farmerA", base+tt.query)
		h.contract(r, "GET", "/v1/stations/{stationId}/history")
		if r.code != 400 || h.errorCode(r) != tt.code {
			t.Errorf("%s: %d %s, want 400/%s", tt.name, r.code, r.body, tt.code)
		}
	}

	dayOK := h.get("farmerA", base+"?granularity=day&from=2026-01-01T00:00:00Z&to=2026-12-01T00:00:00Z")
	if dayOK.code != 200 {
		t.Errorf("a day range of 334 days is allowed: %d %s", dayOK.code, dayOK.body)
	}
}

func TestAlerts(t *testing.T) {
	h := newHarness(t)
	const template = "/v1/stations/{stationId}/alerts"
	base := "/v1/stations/" + stationA + "/alerts"

	r := h.get("farmerA", base)
	h.contract(r, "GET", template)
	active := items(h, r)
	first, _ := active[0].(map[string]any)
	if r.code != 200 || len(active) != 1 || first["severity"] != "warning" || first["cleared_at"] != nil || first["metric"] != "battery_v" {
		t.Fatalf("active alerts: %d %s", r.code, r.body)
	}

	r = h.get("farmerA", base+"?state=all")
	h.contract(r, "GET", template)
	all := items(h, r)
	second, _ := all[1].(map[string]any)
	if len(all) != 2 || second["severity"] != "critical" || second["cleared_at"] == nil {
		t.Fatalf("all alerts, newest first: %s", r.body)
	}

	page1 := h.get("farmerA", base+"?state=all&limit=1")
	h.contract(page1, "GET", template)
	cursor, _ := h.object(page1)["next_cursor"].(string)
	page2 := h.get("farmerA", base+"?state=all&limit=1&cursor="+url.QueryEscape(cursor))
	h.contract(page2, "GET", template)
	older, _ := items(h, page2)[0].(map[string]any)
	if len(items(h, page1)) != 1 || cursor == "" || len(items(h, page2)) != 1 || older["severity"] != "critical" || h.object(page2)["next_cursor"] != nil {
		t.Fatalf("pagination: %s then %s", page1.body, page2.body)
	}

	for _, q := range []string{"?state=bogus", "?limit=0", "?cursor=garbage"} {
		r := h.get("farmerA", base+q)
		h.contract(r, "GET", template)
		if r.code != 400 {
			t.Errorf("%s: %d %s", q, r.code, r.body)
		}
	}

	r = h.get("farmerB", base)
	h.contract(r, "GET", template)
	if r.code != 404 {
		t.Fatalf("farmer B must not read station A's alerts: %d", r.code)
	}
}

func TestAlertsWithoutAnAlertEngineAreEmpty(t *testing.T) {
	h := newHarness(t)
	srv, err := New(Deps{Reader: h.reader, PushTokens: h.tokens, Alerts: NoAlerts{}, Clock: h.clk})
	if err != nil {
		t.Fatal(err)
	}
	h.handler = fakeAuth(testUsers())(srv.Routes())

	r := h.get("farmerA", "/v1/stations/"+stationA+"/alerts")
	h.contract(r, "GET", "/v1/stations/{stationId}/alerts")
	if r.code != 200 || len(items(h, r)) != 0 || h.object(r)["next_cursor"] != nil {
		t.Fatalf("%d %s", r.code, r.body)
	}
}

func TestPushTokens(t *testing.T) {
	h := newHarness(t)
	const create = "/v1/me/push-tokens"
	const remove = "/v1/me/push-tokens/{pushTokenId}"
	body := `{"token":"fcm-token-1","platform":"android"}`

	first := h.do("farmerA", http.MethodPost, create, body)
	h.contract(first, "POST", create)
	id, _ := h.object(first)["id"].(string)
	if first.code != 201 || id == "" {
		t.Fatalf("%d %s", first.code, first.body)
	}

	again := h.do("farmerA", http.MethodPost, create, body)
	h.contract(again, "POST", create)
	if again.code != 201 || h.object(again)["id"] != id {
		t.Fatalf("registering the same token again must return the same registration: %s", again.body)
	}

	other := h.do("farmerB", http.MethodPost, create, body)
	h.contract(other, "POST", create)
	otherID, _ := h.object(other)["id"].(string)
	if other.code != 201 || otherID == id {
		t.Fatalf("another user gets a registration of their own: %s", other.body)
	}

	gone := h.do("farmerA", http.MethodDelete, "/v1/me/push-tokens/"+id, "")
	h.contract(gone, "DELETE", remove)
	if gone.code != 404 || h.errorCode(gone) != "push_token_not_found" {
		t.Fatalf("the token moved to farmer B, so farmer A's registration is gone: %d %s", gone.code, gone.body)
	}

	stolen := h.do("farmerA", http.MethodDelete, "/v1/me/push-tokens/"+otherID, "")
	h.contract(stolen, "DELETE", remove)
	if stolen.code != 404 {
		t.Fatalf("a user must not delete someone else's token: %d", stolen.code)
	}

	deleted := h.do("farmerB", http.MethodDelete, "/v1/me/push-tokens/"+otherID, "")
	h.contract(deleted, "DELETE", remove)
	if deleted.code != 204 {
		t.Fatalf("delete own token: %d %s", deleted.code, deleted.body)
	}

	invalidID := h.do("farmerB", http.MethodDelete, "/v1/me/push-tokens/not-a-uuid", "")
	h.contract(invalidID, "DELETE", remove)
	if invalidID.code != 404 {
		t.Fatalf("a malformed ID: %d", invalidID.code)
	}
}

func TestPushTokenRejectsBadRequests(t *testing.T) {
	h := newHarness(t)
	const create = "/v1/me/push-tokens"

	tests := []struct {
		name        string
		body        string
		contentType string
		code        string
	}{
		{"empty token", `{"token":"","platform":"android"}`, "application/json", "push_token_invalid"},
		{"token too long", `{"token":"` + strings.Repeat("a", 4097) + `","platform":"android"}`, "application/json", "push_token_invalid"},
		{"unsupported platform", `{"token":"x","platform":"ios"}`, "application/json", "platform_invalid"},
		{"missing platform", `{"token":"x"}`, "application/json", "platform_invalid"},
		{"unknown field", `{"token":"x","platform":"android","extra":1}`, "application/json", "body_invalid"},
		{"not JSON", `nope`, "application/json", "body_invalid"},
		{"no content type", `{"token":"x","platform":"android"}`, "", "content_type_invalid"},
		{"body too large", `{"token":"` + strings.Repeat("a", 9000) + `","platform":"android"}`, "application/json", "body_too_large"},
	}
	for _, tt := range tests {
		r := h.doRaw("farmerA", http.MethodPost, create, tt.body, tt.contentType)
		h.contract(r, "POST", create)
		if r.code != 400 || h.errorCode(r) != tt.code {
			t.Errorf("%s: %d %s, want 400/%s", tt.name, r.code, r.body, tt.code)
		}
	}
}

func TestPushTokenLimitPerUser(t *testing.T) {
	h := newHarness(t)
	for i := 0; i < 20; i++ {
		body := `{"token":"token-` + strings.Repeat("x", i+1) + `","platform":"android"}`
		if r := h.do("farmerA", http.MethodPost, "/v1/me/push-tokens", body); r.code != 201 {
			t.Fatalf("token %d: %d %s", i, r.code, r.body)
		}
	}
	r := h.do("farmerA", http.MethodPost, "/v1/me/push-tokens", `{"token":"one-too-many","platform":"android"}`)
	h.contract(r, "POST", "/v1/me/push-tokens")
	if r.code != 400 || h.errorCode(r) != "push_token_limit_reached" {
		t.Fatalf("%d %s", r.code, r.body)
	}
}

func TestUnknownRouteIsAJSON404(t *testing.T) {
	h := newHarness(t)
	r := h.get("admin", "/v1/nothing-here")
	if r.code != 404 || h.errorCode(r) != "route_not_found" {
		t.Fatalf("%d %s", r.code, r.body)
	}
}

func TestResponsesAreNeverCached(t *testing.T) {
	h := newHarness(t)
	for _, target := range []string{"/v1/me", "/v1/stations", "/v1/stations/" + stationB, "/v1/stations/" + stationA + "/latest"} {
		r := h.get("farmerA", target)
		if got := r.header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", target, got)
		}
		if got := r.header.Get("Content-Type"); got != "application/json" {
			t.Errorf("%s: Content-Type = %q", target, got)
		}
	}
}

func TestNewValidatesDependencies(t *testing.T) {
	reader, tokens := NewMemoryReader(), NewMemoryPushTokens()
	bad := []Deps{
		{PushTokens: tokens, Alerts: NoAlerts{}},
		{Reader: reader, Alerts: NoAlerts{}},
		{Reader: reader, PushTokens: tokens},
		{Reader: reader, PushTokens: tokens, Alerts: NoAlerts{}, Health: HealthThresholds{OnlineWithin: -time.Second}},
		{Reader: reader, PushTokens: tokens, Alerts: NoAlerts{}, Health: HealthThresholds{OnlineWithin: time.Hour, StaleWithin: time.Minute}},
	}
	for i, d := range bad {
		if _, err := New(d); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("case %d: err = %v, want invalid", i, err)
		}
	}
	if _, err := New(Deps{Reader: reader, PushTokens: tokens, Alerts: NoAlerts{}}); err != nil {
		t.Errorf("valid dependencies were rejected: %v", err)
	}
}
