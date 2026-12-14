package api

import (
	"log/slog"
	"net/http"
	"strconv"

	"github.com/zikriyonium/TGS/internal/access"
	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
	"github.com/zikriyonium/TGS/internal/stations"
)

const maxFarmerBody = 1024

const defaultFarmerLimit = 50

const maxFarmerLimit = 100

// Farmers serves the endpoints with which a station admin gives farmers
// access to a station. Like the other admin endpoints they are not part of the
// public OpenAPI contract (see api/admin-endpoints.md). Routes needs the
// authentication middleware in front of it.
type Farmers struct {
	svc    *access.Service
	reader Reader
	log    *slog.Logger
}

// NewFarmers creates a Farmers. A nil logger uses slog.Default().
func NewFarmers(svc *access.Service, reader Reader, logger *slog.Logger) (*Farmers, error) {
	if svc == nil || reader == nil {
		return nil, apperr.New(apperr.KindInvalid, "api_config_invalid", "the access service and a reader are required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Farmers{svc: svc, reader: reader, log: logger}, nil
}

// Routes returns the handler of the farmer access endpoints.
func (f *Farmers) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/stations/{stationId}/farmers", f.list)
	mux.HandleFunc("POST /v1/stations/{stationId}/farmers", f.grant)
	mux.HandleFunc("DELETE /v1/stations/{stationId}/farmers/{accessId}", f.revoke)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteError(w, apperr.New(apperr.KindNotFound, "route_not_found", "no such endpoint"))
	})
	return mux
}

func (f *Farmers) fail(w http.ResponseWriter, r *http.Request, err error) {
	if status := httpx.Status(err); status >= 500 && status != http.StatusServiceUnavailable {
		f.log.ErrorContext(r.Context(), "request failed", "error", err)
	}
	httpx.WriteError(w, err)
}

// authorise resolves the station and checks that the caller may give farmers
// access to it. A station the caller may not see is 404; one they can see but
// may not manage is 403.
func (f *Farmers) authorise(w http.ResponseWriter, r *http.Request) (authz.Principal, stations.Station, bool) {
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
	if !p.Can(authz.PermFarmerGrant, authz.Station(id.String())) {
		f.fail(w, r, apperr.New(apperr.KindPermissionDenied, "permission_denied", "you may not manage the farmers of this station"))
		return authz.Principal{}, stations.Station{}, false
	}
	st, err := f.reader.GetStation(r.Context(), id)
	if err != nil {
		f.fail(w, r, err)
		return authz.Principal{}, stations.Station{}, false
	}
	return p, st, true
}

func farmerJSON(a access.Access, email string) map[string]any {
	out := make(map[string]any, 3)
	out["id"] = a.ID
	out["granted_at"] = formatTime(a.GrantedAt)
	if email == "" {
		out["email"] = nil
	} else {
		out["email"] = email
	}
	return out
}

func (f *Farmers) list(w http.ResponseWriter, r *http.Request) {
	_, st, ok := f.authorise(w, r)
	if !ok {
		return
	}

	limit := defaultFarmerLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxFarmerLimit {
			f.fail(w, r, apperr.New(apperr.KindInvalid, "limit_invalid", "limit must be a number from 1 to 100"))
			return
		}
		limit = n
	}
	after, err := parseCursor(r, "farmers")
	if err != nil {
		f.fail(w, r, err)
		return
	}

	rows, err := f.svc.ListFarmers(r.Context(), st.ID, after, limit+1)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = encodeCursor("farmers", rows[limit-1].Access.ID)
	}
	items := make([]any, 0, len(rows))
	for _, v := range rows {
		items = append(items, farmerJSON(v.Access, v.Email))
	}
	httpx.WriteJSON(w, http.StatusOK, pageJSON(items, next))
}

func (f *Farmers) grant(w http.ResponseWriter, r *http.Request) {
	p, st, ok := f.authorise(w, r)
	if !ok {
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	if err := httpx.DecodeJSON(w, r, &req, maxFarmerBody); err != nil {
		f.fail(w, r, err)
		return
	}

	g, err := f.svc.GrantFarmer(r.Context(), p.ID, st.ID, req.Email)
	if err != nil {
		f.fail(w, r, err)
		return
	}

	status := http.StatusOK
	if g.Created {
		status = http.StatusCreated
	}
	body := farmerJSON(g.Access, g.Email)
	body["created"] = g.Created
	httpx.WriteJSON(w, status, body)
}

func (f *Farmers) revoke(w http.ResponseWriter, r *http.Request) {
	p, st, ok := f.authorise(w, r)
	if !ok {
		return
	}
	if err := f.svc.RevokeFarmer(r.Context(), p.ID, st.ID, r.PathValue("accessId")); err != nil {
		f.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
