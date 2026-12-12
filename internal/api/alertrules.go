package api

import (
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

const maxRuleBody = 1024

// AlertRulesDeps are the collaborators of AlertRules.
type AlertRulesDeps struct {
	// Reader finds stations. Required.
	Reader Reader

	// Overrides keeps the stations' own rules. Required.
	Overrides alerts.OverrideStore

	// Base are the default rules. Nil selects alerts.DefaultRules.
	Base []alerts.Rule

	// Clock supplies the current time. Nil uses the system clock.
	Clock clock.Clock

	// Logger receives audit messages. Nil uses slog.Default().
	Logger *slog.Logger
}

// AlertRules serves the alert rules of a station: reading them (anyone who
// can read the station's alerts), changing and resetting them (a station
// admin). Like the other admin endpoints they are not part of the public
// OpenAPI contract (see docs/alerts.md). Routes needs the authentication
// middleware in front of it.
type AlertRules struct {
	d AlertRulesDeps
}

// NewAlertRules creates an AlertRules.
func NewAlertRules(d AlertRulesDeps) (*AlertRules, error) {
	if d.Reader == nil || d.Overrides == nil {
		return nil, apperr.New(apperr.KindInvalid, "api_config_invalid", "a reader and an override store are required")
	}
	if d.Base == nil {
		d.Base = alerts.DefaultRules()
	}
	if err := alerts.ValidateRules(d.Base); err != nil {
		return nil, err
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &AlertRules{d: d}, nil
}

// Routes returns the handler of the alert rule endpoints.
func (a *AlertRules) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/stations/{stationId}/alert-rules", a.list)
	mux.HandleFunc("PUT /v1/stations/{stationId}/alert-rules/{metric}/{direction}", a.put)
	mux.HandleFunc("DELETE /v1/stations/{stationId}/alert-rules/{metric}/{direction}", a.remove)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteError(w, apperr.New(apperr.KindNotFound, "route_not_found", "no such endpoint"))
	})
	return mux
}

func (a *AlertRules) fail(w http.ResponseWriter, r *http.Request, err error) {
	if status := httpx.Status(err); status >= 500 && status != http.StatusServiceUnavailable {
		a.d.Logger.ErrorContext(r.Context(), "request failed", "error", err)
	}
	httpx.WriteError(w, err)
}

// authorise resolves the station and checks the permission. A station the
// caller may not see is 404; one they can see but may not change is 403.
func (a *AlertRules) authorise(w http.ResponseWriter, r *http.Request, perm authz.Permission) (authz.Principal, stations.Station, bool) {
	p, ok := identity.PrincipalFromContext(r.Context())
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		httpx.WriteError(w, apperr.New(apperr.KindUnauthenticated, "unauthenticated", "authentication required"))
		return authz.Principal{}, stations.Station{}, false
	}
	id, err := stations.ParseStationID(r.PathValue("stationId"))
	if err != nil || !p.Can(authz.PermStationRead, authz.Station(id.String())) {
		httpx.WriteError(w, apperr.New(apperr.KindNotFound, "station_not_found", "station not found"))
		return authz.Principal{}, stations.Station{}, false
	}
	if !p.Can(perm, authz.Station(id.String())) {
		a.fail(w, r, apperr.New(apperr.KindPermissionDenied, "permission_denied", "you may not change the alert rules of this station"))
		return authz.Principal{}, stations.Station{}, false
	}
	st, err := a.d.Reader.GetStation(r.Context(), id)
	if err != nil {
		a.fail(w, r, err)
		return authz.Principal{}, stations.Station{}, false
	}
	return p, st, true
}

type ruleKey struct {
	metric    telemetry.Metric
	direction alerts.Direction
}

func ruleKeyFromPath(r *http.Request) (ruleKey, error) {
	k := ruleKey{metric: telemetry.Metric(r.PathValue("metric")), direction: alerts.Direction(r.PathValue("direction"))}
	if !alerts.KnownMetric(k.metric) || !k.direction.Valid() {
		return ruleKey{}, apperr.New(apperr.KindInvalid, "alert_rule_invalid", "the metric or the direction is not known")
	}
	return k, nil
}

func ruleJSON(r alerts.Rule, custom bool) map[string]any {
	levels := make([]any, 0, len(r.Levels))
	for _, l := range r.Levels {
		levels = append(levels, map[string]any{"severity": string(l.Severity), "limit": l.Limit})
	}
	out := make(map[string]any, 6)
	out["metric"] = string(r.Metric)
	out["direction"] = string(r.Direction)
	out["levels"] = levels
	out["hysteresis"] = r.Hysteresis
	out["disabled"] = false
	out["custom"] = custom
	return out
}

func disabledJSON(k ruleKey) map[string]any {
	out := make(map[string]any, 6)
	out["metric"] = string(k.metric)
	out["direction"] = string(k.direction)
	out["levels"] = []any{}
	out["hysteresis"] = 0.0
	out["disabled"] = true
	out["custom"] = true
	return out
}

type ruleItem struct {
	key  ruleKey
	body map[string]any
}

func (a *AlertRules) list(w http.ResponseWriter, r *http.Request) {
	_, st, ok := a.authorise(w, r, authz.PermAlertRead)
	if !ok {
		return
	}
	overrides, err := a.d.Overrides.Overrides(r.Context(), st.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	effective, _ := alerts.Merge(a.d.Base, overrides)

	custom := make(map[ruleKey]bool)
	var items []ruleItem
	for _, o := range overrides {
		k := ruleKey{metric: o.Metric, direction: o.Direction}
		if o.Disabled {
			items = append(items, ruleItem{key: k, body: disabledJSON(k)})
		} else {
			custom[k] = true
		}
	}
	for _, rule := range effective {
		k := ruleKey{metric: rule.Metric, direction: rule.Direction}
		items = append(items, ruleItem{key: k, body: ruleJSON(rule, custom[k])})
	}
	slices.SortFunc(items, func(x, y ruleItem) int {
		if c := strings.Compare(string(x.key.metric), string(y.key.metric)); c != 0 {
			return c
		}
		return strings.Compare(string(x.key.direction), string(y.key.direction))
	})

	out := make([]any, 0, len(items))
	for _, it := range items {
		out = append(out, it.body)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (a *AlertRules) put(w http.ResponseWriter, r *http.Request) {
	p, st, ok := a.authorise(w, r, authz.PermConfigWrite)
	if !ok {
		return
	}
	key, err := ruleKeyFromPath(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}

	var req struct {
		Disabled   bool     `json:"disabled"`
		Critical   *float64 `json:"critical_limit"`
		Warning    *float64 `json:"warning_limit"`
		Hysteresis *float64 `json:"hysteresis"`
	}
	if err := httpx.DecodeJSON(w, r, &req, maxRuleBody); err != nil {
		a.fail(w, r, err)
		return
	}

	o := alerts.Override{
		Metric: key.metric, Direction: key.direction, Disabled: req.Disabled,
		Critical: req.Critical, Warning: req.Warning, Hysteresis: req.Hysteresis,
		UpdatedAt: a.d.Clock.Now().UTC(), UpdatedBy: p.ID,
	}
	if o.Disabled {
		o.Critical, o.Warning, o.Hysteresis = nil, nil, nil
	}
	if err := o.Validate(); err != nil {
		a.fail(w, r, err)
		return
	}

	var effective alerts.Rule
	if !o.Disabled {
		var base *alerts.Rule
		for i := range a.d.Base {
			if a.d.Base[i].Metric == key.metric && a.d.Base[i].Direction == key.direction {
				b := a.d.Base[i]
				base = &b
			}
		}
		if effective, err = o.Rule(base); err != nil {
			a.fail(w, r, err)
			return
		}
	}

	if err := a.d.Overrides.PutOverride(r.Context(), st.ID, o); err != nil {
		a.fail(w, r, err)
		return
	}
	a.d.Logger.InfoContext(r.Context(), "audit", "action", "alert_rule_changed", "actor", p.ID,
		"station", st.ID.String(), "metric", string(key.metric), "direction", string(key.direction), "disabled", o.Disabled)

	if o.Disabled {
		httpx.WriteJSON(w, http.StatusOK, disabledJSON(key))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ruleJSON(effective, true))
}

func (a *AlertRules) remove(w http.ResponseWriter, r *http.Request) {
	p, st, ok := a.authorise(w, r, authz.PermConfigWrite)
	if !ok {
		return
	}
	key, err := ruleKeyFromPath(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.d.Overrides.DeleteOverride(r.Context(), st.ID, key.metric, key.direction); err != nil {
		a.fail(w, r, err)
		return
	}
	a.d.Logger.InfoContext(r.Context(), "audit", "action", "alert_rule_reset", "actor", p.ID,
		"station", st.ID.String(), "metric", string(key.metric), "direction", string(key.direction))

	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
