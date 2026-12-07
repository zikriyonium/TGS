package api

import (
	"net/http"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
)

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

const maxPushBody = 8192

func (s *Server) getMe(w http.ResponseWriter, r *http.Request) {
	p, ok := s.principal(w, r)
	if !ok {
		return
	}
	assignments := make([]any, 0, len(p.Assignments))
	for _, a := range p.Assignments {
		if a.Validate() != nil {
			continue
		}
		var stationID any
		if a.Scope.Kind == authz.ScopeStation {
			stationID = a.Scope.StationID
		}
		assignments = append(assignments, map[string]any{"role": string(a.Role), "station_id": stationID})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"subject": p.ID, "assignments": assignments})
}

func (s *Server) registerPushToken(w http.ResponseWriter, r *http.Request) {
	p, ok := s.principal(w, r)
	if !ok {
		return
	}
	var req struct {
		Token    string `json:"token"`
		Platform string `json:"platform"`
	}
	if err := httpx.DecodeJSON(w, r, &req, maxPushBody); err != nil {
		s.fail(w, r, err)
		return
	}
	if req.Token == "" || len(req.Token) > 4096 || !utf8.ValidString(req.Token) {
		s.fail(w, r, apperr.New(apperr.KindInvalid, "push_token_invalid", "token must be 1 to 4096 characters"))
		return
	}
	if req.Platform != "android" {
		s.fail(w, r, apperr.New(apperr.KindInvalid, "platform_invalid", "platform must be android"))
		return
	}

	reg, err := s.d.PushTokens.Register(r.Context(), p.ID, req.Token, req.Platform)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": reg.ID, "created_at": formatTime(reg.CreatedAt)})
}

func (s *Server) deletePushToken(w http.ResponseWriter, r *http.Request) {
	p, ok := s.principal(w, r)
	if !ok {
		return
	}
	id := r.PathValue("pushTokenId")
	if !uuidPattern.MatchString(id) {
		s.fail(w, r, apperr.New(apperr.KindNotFound, "push_token_not_found", "push token not found"))
		return
	}
	if err := s.d.PushTokens.Delete(r.Context(), p.ID, id); err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// visibleStations works out which stations the caller may list.
func visibleStations(p authz.Principal) StationScope {
	if p.Can(authz.PermStationRead, authz.Global()) {
		return StationScope{All: true}
	}
	var scope StationScope
	seen := make(map[string]bool)
	for _, a := range p.Assignments {
		if a.Validate() != nil || a.Scope.Kind != authz.ScopeStation || seen[a.Scope.StationID] {
			continue
		}
		if !p.Can(authz.PermStationRead, a.Scope) {
			continue
		}
		id, err := stations.ParseStationID(a.Scope.StationID)
		if err != nil {
			continue
		}
		seen[a.Scope.StationID] = true
		scope.IDs = append(scope.IDs, id)
	}
	return scope
}

func stationJSON(st stations.Station) map[string]any {
	out := make(map[string]any, 8)
	out["id"] = st.ID.String()
	out["code"] = string(st.Code)
	out["name"] = st.Name
	out["village"] = st.Village
	out["district"] = st.District
	out["state"] = st.State
	out["created_at"] = formatTime(st.CreatedAt)
	if st.ClosedAt.IsZero() {
		out["closed_at"] = nil
	} else {
		out["closed_at"] = formatTime(st.ClosedAt)
	}
	return out
}

func (s *Server) listStations(w http.ResponseWriter, r *http.Request) {
	p, ok := s.principal(w, r)
	if !ok {
		return
	}
	limit, err := parseLimit(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	after, err := parseCursor(r, "stations")
	if err != nil {
		s.fail(w, r, err)
		return
	}

	items := make([]any, 0)
	next := ""
	if scope := visibleStations(p); scope.All || len(scope.IDs) > 0 {
		rows, err := s.d.Reader.ListStations(r.Context(), scope, after, limit+1)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if len(rows) > limit {
			rows = rows[:limit]
			next = encodeCursor("stations", string(rows[limit-1].Code))
		}
		for _, st := range rows {
			items = append(items, stationJSON(st))
		}
	}
	httpx.WriteJSON(w, http.StatusOK, pageJSON(items, next))
}

func (s *Server) getStation(w http.ResponseWriter, r *http.Request) {
	st, ok := s.visibleStation(w, r, authz.PermStationRead)
	if !ok {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, stationJSON(st))
}

func valuesJSON(sample telemetry.Sample) map[string]any {
	out := make(map[string]any, len(sample.Values))
	for m, v := range sample.Values {
		out[string(m)] = v
	}
	return out
}

func faultedList(sample telemetry.Sample) []string {
	out := make([]string, 0, len(sample.Faulted))
	for m, faulted := range sample.Faulted {
		if faulted {
			out = append(out, string(m))
		}
	}
	slices.Sort(out)
	return out
}

func (s *Server) getLatestReading(w http.ResponseWriter, r *http.Request) {
	st, ok := s.visibleStation(w, r, authz.PermTelemetryRead)
	if !ok {
		return
	}
	sample, err := s.d.Reader.LatestSample(r.Context(), st.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}

	age := int64(s.d.Clock.Now().Sub(sample.ReceivedAt) / time.Second)
	if age < 0 {
		age = 0
	}
	out := make(map[string]any, 9)
	out["station_id"] = st.ID.String()
	out["received_at"] = formatTime(sample.ReceivedAt)
	out["device_time"] = formatTime(sample.DeviceTime)
	out["clock_synced"] = sample.ClockSynced
	out["calibration_version"] = sample.CalibrationVersion
	out["simulated"] = sample.Simulated
	out["values"] = valuesJSON(sample)
	out["faulted"] = faultedList(sample)
	out["age_seconds"] = age
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Server) connectivity(age time.Duration) string {
	switch {
	case age <= s.d.Health.OnlineWithin:
		return "online"
	case age <= s.d.Health.StaleWithin:
		return "stale"
	default:
		return "offline"
	}
}

func (s *Server) getStationHealth(w http.ResponseWriter, r *http.Request) {
	st, ok := s.visibleStation(w, r, authz.PermStationRead)
	if !ok {
		return
	}
	now := s.d.Clock.Now()

	out := make(map[string]any, 7)
	out["station_id"] = st.ID.String()

	sample, err := s.d.Reader.LatestSample(r.Context(), st.ID)
	switch {
	case err == nil:
		out["status"] = s.connectivity(now.Sub(sample.ReceivedAt))
		out["last_seen_at"] = formatTime(sample.ReceivedAt)
		if v, has := sample.Values[telemetry.MetricBatteryV]; has {
			out["battery_v"] = v
		} else {
			out["battery_v"] = nil
		}
		out["faulted_metrics"] = faultedList(sample)
		out["simulated"] = sample.Simulated
	case apperr.CodeOf(err) == "reading_not_found":
		out["status"] = "offline"
		out["last_seen_at"] = nil
		out["battery_v"] = nil
		out["faulted_metrics"] = []string{}
		out["simulated"] = false
	default:
		s.fail(w, r, err)
		return
	}

	completeness, has, err := s.d.Reader.Completeness24h(r.Context(), st.ID, now)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if has {
		out["completeness_24h"] = completeness
	} else {
		out["completeness_24h"] = nil
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func parseTimeParam(r *http.Request, name string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get(name))
	if err != nil {
		return time.Time{}, apperr.New(apperr.KindInvalid, "time_invalid", "from and to must be RFC 3339 timestamps, for example 2026-12-06T00:30:00Z")
	}
	return t.UTC(), nil
}

func historyItemJSON(a telemetry.Aggregate) map[string]any {
	versions := make([]int64, 0, len(a.CalibrationVersions))
	for _, v := range a.CalibrationVersions {
		versions = append(versions, int64(v))
	}
	metrics := make(map[string]any, len(a.Metrics))
	for m, st := range a.Metrics {
		metrics[string(m)] = map[string]any{"count": st.Count, "min": st.Min, "max": st.Max, "mean": st.Mean}
	}

	out := make(map[string]any, 10)
	out["window_start"] = formatTime(a.Start)
	out["window_end"] = formatTime(a.End)
	out["sample_count"] = a.SampleCount
	out["expected_count"] = a.ExpectedCount
	out["completeness"] = a.Completeness
	out["partial"] = a.Partial
	out["simulated"] = a.Simulated
	out["calibration_versions"] = versions
	out["rain_total_mm"] = a.RainTotalMM
	out["metrics"] = metrics
	return out
}

func (s *Server) listHistory(w http.ResponseWriter, r *http.Request) {
	st, ok := s.visibleStation(w, r, authz.PermTelemetryRead)
	if !ok {
		return
	}

	g := timeseries.Granularity(r.URL.Query().Get("granularity"))
	if !g.Valid() {
		s.fail(w, r, apperr.New(apperr.KindInvalid, "granularity_invalid", "granularity must be hour or day"))
		return
	}
	from, err := parseTimeParam(r, "from")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	to, err := parseTimeParam(r, "to")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if !to.After(from) {
		s.fail(w, r, apperr.New(apperr.KindInvalid, "time_range_invalid", "to must be after from"))
		return
	}
	maxRange := 31 * 24 * time.Hour
	if g == timeseries.GranularityDay {
		maxRange = 366 * 24 * time.Hour
	}
	if to.Sub(from) > maxRange {
		s.fail(w, r, apperr.New(apperr.KindInvalid, "range_too_large", "the range may be at most 31 days for hour and 366 days for day"))
		return
	}
	limit, err := parseLimit(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	after, err := parseCursor(r, "history")
	if err != nil {
		s.fail(w, r, err)
		return
	}

	lower := from
	if after != "" {
		last, err := time.Parse(time.RFC3339Nano, after)
		if err != nil {
			s.fail(w, r, errCursorInvalid())
			return
		}
		if next := last.UTC().Add(time.Microsecond); next.After(lower) {
			lower = next
		}
	}

	items := make([]any, 0)
	next := ""
	if lower.Before(to) {
		rows, err := s.d.Reader.History(r.Context(), st.ID, g, lower, to, limit+1)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if len(rows) > limit {
			rows = rows[:limit]
			next = encodeCursor("history", formatTime(rows[limit-1].Start))
		}
		for _, a := range rows {
			items = append(items, historyItemJSON(a))
		}
	}
	httpx.WriteJSON(w, http.StatusOK, pageJSON(items, next))
}

func alertJSON(a Alert) map[string]any {
	out := make(map[string]any, 9)
	out["id"] = a.ID
	out["station_id"] = a.StationID
	out["metric"] = string(a.Metric)
	out["value"] = a.Value
	out["limit"] = a.Limit
	out["severity"] = a.Severity
	out["raised_at"] = formatTime(a.RaisedAt)
	if a.ClearedAt == nil {
		out["cleared_at"] = nil
	} else {
		out["cleared_at"] = formatTime(*a.ClearedAt)
	}
	if a.AcknowledgedAt == nil {
		out["acknowledged_at"] = nil
	} else {
		out["acknowledged_at"] = formatTime(*a.AcknowledgedAt)
	}
	return out
}

func (s *Server) listAlerts(w http.ResponseWriter, r *http.Request) {
	st, ok := s.visibleStation(w, r, authz.PermAlertRead)
	if !ok {
		return
	}

	activeOnly := true
	switch r.URL.Query().Get("state") {
	case "", "active":
	case "all":
		activeOnly = false
	default:
		s.fail(w, r, apperr.New(apperr.KindInvalid, "state_invalid", "state must be active or all"))
		return
	}
	limit, err := parseLimit(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	after, err := parseCursor(r, "alerts")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var before time.Time
	if after != "" {
		before, err = time.Parse(time.RFC3339Nano, after)
		if err != nil {
			s.fail(w, r, errCursorInvalid())
			return
		}
	}

	rows, err := s.d.Alerts.List(r.Context(), st.ID, activeOnly, limit+1, before.UTC())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = encodeCursor("alerts", formatTime(rows[limit-1].RaisedAt))
	}
	items := make([]any, 0, len(rows))
	for _, a := range rows {
		items = append(items, alertJSON(a))
	}
	httpx.WriteJSON(w, http.StatusOK, pageJSON(items, next))
}
