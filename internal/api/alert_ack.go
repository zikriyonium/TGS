package api

import (
	"net/http"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
	"github.com/zikriyonium/TGS/internal/stations"
)

// acknowledgeAlert handles POST /v1/stations/{stationId}/alerts/{alertId}/ack.
//
// A station the caller may not see is 404, as everywhere. A station the caller
// can see but may not change alerts of (a farmer) is 403.
func (s *Server) acknowledgeAlert(w http.ResponseWriter, r *http.Request) {
	p, ok := s.principal(w, r)
	if !ok {
		return
	}
	acker, ok := s.d.Alerts.(AlertAcker)
	if !ok {
		httpx.WriteError(w, apperr.New(apperr.KindNotFound, "route_not_found", "no such endpoint"))
		return
	}

	id, err := stations.ParseStationID(r.PathValue("stationId"))
	if err != nil || !p.Can(authz.PermStationRead, authz.Station(id.String())) {
		s.stationNotFound(w)
		return
	}
	if !p.Can(authz.PermAlertAck, authz.Station(id.String())) {
		s.fail(w, r, apperr.New(apperr.KindPermissionDenied, "permission_denied", "you may not acknowledge alerts of this station"))
		return
	}

	alertID := r.PathValue("alertId")
	if !uuidPattern.MatchString(alertID) {
		s.fail(w, r, alerts.NotFound())
		return
	}

	a, err := acker.Acknowledge(r.Context(), id, alertID, p.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, alertJSON(a))
}
