package api

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
	"github.com/zikriyonium/TGS/internal/signup"
	"github.com/zikriyonium/TGS/internal/stations"
)

const maxInviteBody = 1024

const maxSignupBody = 2048

// Admin serves the station-admin sign-up endpoints. They are deliberately not
// part of the public OpenAPI contract (see api/admin-endpoints.md).
//
// Routes needs the authentication middleware in front of it. A caller who is
// signed in but lacks the permission gets 404, exactly as if the endpoint did
// not exist. PublicRoutes needs no authentication; the invite code is the
// credential.
type Admin struct {
	svc *signup.Service
	log *slog.Logger
}

// NewAdmin creates an Admin. A nil logger uses slog.Default().
func NewAdmin(svc *signup.Service, logger *slog.Logger) (*Admin, error) {
	if svc == nil {
		return nil, apperr.New(apperr.KindInvalid, "api_config_invalid", "the sign-up service is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Admin{svc: svc, log: logger}, nil
}

// Routes returns the authenticated admin endpoints under /v1/admin/.
func (a *Admin) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/admin/invites", a.createInvite)
	mux.HandleFunc("GET /v1/admin/signup-requests", a.listRequests)
	mux.HandleFunc("POST /v1/admin/signup-requests/{requestId}/approve", a.approve)
	mux.HandleFunc("POST /v1/admin/signup-requests/{requestId}/reject", a.reject)
	mux.HandleFunc("/", a.notFound)
	return mux
}

// PublicRoutes returns the unauthenticated sign-up endpoint.
func (a *Admin) PublicRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/signup/station-admin", a.signUp)
	mux.HandleFunc("/", a.notFound)
	return mux
}

func (a *Admin) notFound(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteError(w, apperr.New(apperr.KindNotFound, "route_not_found", "no such endpoint"))
}

// require returns the caller if they hold perm globally. Otherwise it writes
// 401 (not signed in) or 404 (no permission) and returns false.
func (a *Admin) require(w http.ResponseWriter, r *http.Request, perm authz.Permission) (authz.Principal, bool) {
	p, ok := identity.PrincipalFromContext(r.Context())
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		httpx.WriteError(w, apperr.New(apperr.KindUnauthenticated, "unauthenticated", "authentication required"))
		return authz.Principal{}, false
	}
	if !p.Can(perm, authz.Global()) {
		a.notFound(w, r)
		return authz.Principal{}, false
	}
	return p, true
}

func (a *Admin) fail(w http.ResponseWriter, r *http.Request, err error) {
	if status := httpx.Status(err); status >= 500 && status != http.StatusServiceUnavailable {
		a.log.ErrorContext(r.Context(), "request failed", "error", err)
	}
	httpx.WriteError(w, err)
}

func requestID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("requestId")
	if !uuidPattern.MatchString(id) {
		httpx.WriteError(w, signup.RequestNotFound())
		return "", false
	}
	return id, true
}

func (a *Admin) createInvite(w http.ResponseWriter, r *http.Request) {
	p, ok := a.require(w, r, authz.PermStationAdminInvite)
	if !ok {
		return
	}

	var req struct {
		StationID      string `json:"station_id"`
		ExpiresInHours *int   `json:"expires_in_hours"`
	}
	if err := httpx.DecodeJSON(w, r, &req, maxInviteBody); err != nil {
		a.fail(w, r, err)
		return
	}
	station, err := stations.ParseStationID(req.StationID)
	if err != nil {
		a.fail(w, r, apperr.New(apperr.KindInvalid, "station_id_invalid", "station_id must be the UUID of a station"))
		return
	}
	var ttl time.Duration
	if req.ExpiresInHours != nil {
		if *req.ExpiresInHours < 1 || *req.ExpiresInHours > 336 {
			a.fail(w, r, apperr.New(apperr.KindInvalid, "invite_ttl_invalid", "expires_in_hours must be from 1 to 336"))
			return
		}
		ttl = time.Duration(*req.ExpiresInHours) * time.Hour
	}

	code, invite, err := a.svc.CreateInvite(r.Context(), p.ID, station, ttl)
	if err != nil {
		a.fail(w, r, err)
		return
	}

	out := make(map[string]any, 4)
	out["id"] = invite.ID
	out["code"] = code
	out["station_id"] = invite.Station.String()
	out["expires_at"] = formatTime(invite.ExpiresAt)
	httpx.WriteJSON(w, http.StatusCreated, out)
}

func requestJSON(r signup.Request) map[string]any {
	out := make(map[string]any, 6)
	out["id"] = r.ID
	out["station_id"] = r.Station.String()
	out["status"] = r.Status
	out["created_at"] = formatTime(r.CreatedAt)
	if r.DecidedAt.IsZero() {
		out["decided_at"] = nil
	} else {
		out["decided_at"] = formatTime(r.DecidedAt)
	}
	return out
}

func (a *Admin) listRequests(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.require(w, r, authz.PermUserManage); !ok {
		return
	}
	pending, err := a.svc.ListPending(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}

	items := make([]any, 0, len(pending))
	for _, p := range pending {
		item := requestJSON(p.Request)
		if p.Email == "" {
			item["email"] = nil
		} else {
			item["email"] = p.Email
		}
		items = append(items, item)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *Admin) approve(w http.ResponseWriter, r *http.Request) {
	p, ok := a.require(w, r, authz.PermUserManage)
	if !ok {
		return
	}
	id, ok := requestID(w, r)
	if !ok {
		return
	}
	req, err := a.svc.Approve(r.Context(), id, p.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, requestJSON(req))
}

func (a *Admin) reject(w http.ResponseWriter, r *http.Request) {
	p, ok := a.require(w, r, authz.PermUserManage)
	if !ok {
		return
	}
	id, ok := requestID(w, r)
	if !ok {
		return
	}
	req, err := a.svc.Reject(r.Context(), id, p.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, requestJSON(req))
}

func (a *Admin) signUp(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code     string `json:"code"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := httpx.DecodeJSON(w, r, &req, maxSignupBody); err != nil {
		a.fail(w, r, err)
		return
	}

	request, err := a.svc.Redeem(r.Context(), req.Code, req.Email, req.Password)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"request_id": request.ID, "status": request.Status})
}
