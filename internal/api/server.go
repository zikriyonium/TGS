// Package api implements the REST API described by api/openapi/v1.json.
//
// Authentication is done by middleware in front of Routes (see
// identity.Authenticate); the handlers read the authenticated principal from
// the request context and check permissions themselves, because a station the
// caller may not see must look exactly like a station that does not exist.
package api

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
	"github.com/zikriyonium/TGS/internal/stations"
)

const defaultLimit = 100

const maxLimit = 500

// HealthThresholds decide a station's connectivity status from the age of its
// newest record: online up to OnlineWithin, stale up to StaleWithin, offline
// beyond. These values are PROPOSED.
type HealthThresholds struct {
	OnlineWithin time.Duration
	StaleWithin  time.Duration
}

// Deps are the collaborators of the Server.
type Deps struct {
	// Reader gives access to stations and telemetry. Required.
	Reader Reader

	// PushTokens stores push notification tokens. Required.
	PushTokens PushTokens

	// Alerts lists alerts. Required; use NoAlerts until the alert engine exists.
	Alerts AlertSource

	// Clock supplies the current time. Nil uses the system clock.
	Clock clock.Clock

	// Logger receives error messages. Nil uses slog.Default().
	Logger *slog.Logger

	// Health sets the connectivity thresholds. Zero values select 2 minutes
	// (online) and 15 minutes (stale).
	Health HealthThresholds
}

// Server serves the API.
type Server struct {
	d Deps
}

// New creates a Server.
func New(d Deps) (*Server, error) {
	if d.Reader == nil || d.PushTokens == nil || d.Alerts == nil {
		return nil, apperr.New(apperr.KindInvalid, "api_config_invalid", "reader, push token store and alert source are required")
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Health.OnlineWithin == 0 {
		d.Health.OnlineWithin = 2 * time.Minute
	}
	if d.Health.StaleWithin == 0 {
		d.Health.StaleWithin = 15 * time.Minute
	}
	if d.Health.OnlineWithin < 0 || d.Health.StaleWithin < d.Health.OnlineWithin {
		return nil, apperr.New(apperr.KindInvalid, "api_config_invalid", "health thresholds must be positive and the stale limit must not be below the online limit")
	}
	return &Server{d: d}, nil
}

// Routes returns the handler of all /v1 endpoints. It does not authenticate:
// wrap it in the authentication middleware.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/me", s.getMe)
	mux.HandleFunc("POST /v1/me/push-tokens", s.registerPushToken)
	mux.HandleFunc("DELETE /v1/me/push-tokens/{pushTokenId}", s.deletePushToken)
	mux.HandleFunc("GET /v1/stations", s.listStations)
	mux.HandleFunc("GET /v1/stations/{stationId}", s.getStation)
	mux.HandleFunc("GET /v1/stations/{stationId}/latest", s.getLatestReading)
	mux.HandleFunc("GET /v1/stations/{stationId}/health", s.getStationHealth)
	mux.HandleFunc("GET /v1/stations/{stationId}/history", s.listHistory)
	mux.HandleFunc("GET /v1/stations/{stationId}/alerts", s.listAlerts)
	mux.HandleFunc("POST /v1/stations/{stationId}/alerts/{alertId}/ack", s.acknowledgeAlert)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteError(w, apperr.New(apperr.KindNotFound, "route_not_found", "no such endpoint"))
	})
	return mux
}

func (s *Server) principal(w http.ResponseWriter, r *http.Request) (authz.Principal, bool) {
	p, ok := identity.PrincipalFromContext(r.Context())
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		httpx.WriteError(w, apperr.New(apperr.KindUnauthenticated, "unauthenticated", "authentication required"))
		return authz.Principal{}, false
	}
	return p, true
}

// fail writes err and logs it when it is a server-side problem.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch status := httpx.Status(err); {
	case status >= 500 && status != http.StatusServiceUnavailable:
		s.d.Logger.ErrorContext(r.Context(), "request failed", "error", err)
	case status == http.StatusServiceUnavailable:
		s.d.Logger.WarnContext(r.Context(), "dependency unavailable", "code", apperr.CodeOf(err))
	}
	httpx.WriteError(w, err)
}

func (s *Server) stationNotFound(w http.ResponseWriter) {
	httpx.WriteError(w, apperr.New(apperr.KindNotFound, "station_not_found", "station not found"))
}

// visibleStation resolves the {stationId} path value to a station the caller
// holds perm on. When it returns false the response has been written. A
// malformed ID, an unknown station and a station the caller may not see all
// give the same 404.
func (s *Server) visibleStation(w http.ResponseWriter, r *http.Request, perm authz.Permission) (stations.Station, bool) {
	p, ok := s.principal(w, r)
	if !ok {
		return stations.Station{}, false
	}
	id, err := stations.ParseStationID(r.PathValue("stationId"))
	if err != nil || !p.Can(perm, authz.Station(id.String())) {
		s.stationNotFound(w)
		return stations.Station{}, false
	}
	st, err := s.d.Reader.GetStation(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return stations.Station{}, false
	}
	return st, true
}

func parseLimit(r *http.Request) (int, error) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return defaultLimit, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maxLimit {
		return 0, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be a number from 1 to 500")
	}
	return n, nil
}

func parseCursor(r *http.Request, kind string) (string, error) {
	raw := r.URL.Query().Get("cursor")
	if raw == "" {
		return "", nil
	}
	return decodeCursor(kind, raw)
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func pageJSON(items []any, next string) map[string]any {
	out := map[string]any{"items": items}
	if next == "" {
		out["next_cursor"] = nil
	} else {
		out["next_cursor"] = next
	}
	return out
}
