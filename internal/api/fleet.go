package api

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/fleet"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
	"github.com/zikriyonium/TGS/internal/stations"
)

const maxFleetBody = 4096

// Fleet serves the fleet administration endpoints under /v1/admin/stations and
// /v1/admin/devices. Like the sign-up endpoints they are not part of the
// public OpenAPI contract (see api/admin-endpoints.md). Routes needs the
// authentication middleware in front of it. A signed-in caller without the
// permission gets 404, as if the endpoint did not exist.
type Fleet struct {
	svc *fleet.Service
	log *slog.Logger
}

// NewFleet creates a Fleet. A nil logger uses slog.Default().
func NewFleet(svc *fleet.Service, logger *slog.Logger) (*Fleet, error) {
	if svc == nil {
		return nil, apperr.New(apperr.KindInvalid, "api_config_invalid", "the fleet service is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Fleet{svc: svc, log: logger}, nil
}

// Routes returns the handler of the fleet administration endpoints.
func (f *Fleet) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/admin/stations", f.createStation)
	mux.HandleFunc("POST /v1/admin/stations/{stationId}/close", f.closeStation)
	mux.HandleFunc("GET /v1/admin/stations/{stationId}/devices", f.listBindings)
	mux.HandleFunc("POST /v1/admin/stations/{stationId}/devices", f.bindDevice)
	mux.HandleFunc("POST /v1/admin/stations/{stationId}/devices/replace", f.replaceDevice)
	mux.HandleFunc("POST /v1/admin/devices", f.registerDevice)
	mux.HandleFunc("GET /v1/admin/devices", f.listDevices)
	mux.HandleFunc("GET /v1/admin/devices/{deviceId}", f.getDevice)
	mux.HandleFunc("POST /v1/admin/devices/{deviceId}/revoke", f.revokeDevice)
	mux.HandleFunc("/", f.notFound)
	return mux
}

func (f *Fleet) notFound(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteError(w, apperr.New(apperr.KindNotFound, "route_not_found", "no such endpoint"))
}

func (f *Fleet) fail(w http.ResponseWriter, r *http.Request, err error) {
	if status := httpx.Status(err); status >= 500 && status != http.StatusServiceUnavailable {
		f.log.ErrorContext(r.Context(), "request failed", "error", err)
	}
	httpx.WriteError(w, err)
}

// requireGlobal returns the caller if they hold perm globally. Otherwise it
// writes 401 (not signed in) or 404 (no permission) and returns false.
func requireGlobal(w http.ResponseWriter, r *http.Request, perm authz.Permission) (authz.Principal, bool) {
	p, ok := identity.PrincipalFromContext(r.Context())
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		httpx.WriteError(w, apperr.New(apperr.KindUnauthenticated, "unauthenticated", "authentication required"))
		return authz.Principal{}, false
	}
	if !p.Can(perm, authz.Global()) {
		httpx.WriteError(w, apperr.New(apperr.KindNotFound, "route_not_found", "no such endpoint"))
		return authz.Principal{}, false
	}
	return p, true
}

func stationFromPath(r *http.Request) (stations.StationID, error) {
	id, err := stations.ParseStationID(r.PathValue("stationId"))
	if err != nil {
		return stations.StationID{}, apperr.New(apperr.KindNotFound, "station_not_found", "station not found")
	}
	return id, nil
}

func deviceFromPath(r *http.Request) (devices.DeviceID, error) {
	id, err := devices.ParseDeviceID(r.PathValue("deviceId"))
	if err != nil {
		return "", devices.DeviceNotFound()
	}
	return id, nil
}

// optionalTime parses an optional RFC 3339 time. An absent or empty value is
// the zero time.
func optionalTime(raw *string) (time.Time, error) {
	if raw == nil || *raw == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, *raw)
	if err != nil {
		return time.Time{}, apperr.New(apperr.KindInvalid, "time_invalid", "times must be RFC 3339 timestamps, for example 2026-12-06T10:00:00Z")
	}
	return t.UTC(), nil
}

func deviceJSON(d devices.Device) map[string]any {
	out := make(map[string]any, 4)
	out["device_id"] = string(d.ID)
	out["simulated"] = d.Simulated
	out["created_at"] = formatTime(d.CreatedAt)
	if d.Revoked() {
		out["revoked_at"] = formatTime(d.RevokedAt)
	} else {
		out["revoked_at"] = nil
	}
	return out
}

func bindingJSON(b stations.Binding) map[string]any {
	out := make(map[string]any, 4)
	out["station_id"] = b.StationID.String()
	out["device_id"] = string(b.DeviceID)
	out["from"] = formatTime(b.From)
	if b.To.IsZero() {
		out["to"] = nil
	} else {
		out["to"] = formatTime(b.To)
	}
	return out
}

func (f *Fleet) createStation(w http.ResponseWriter, r *http.Request) {
	p, ok := requireGlobal(w, r, authz.PermStationManage)
	if !ok {
		return
	}
	var req struct {
		Name     string `json:"name"`
		Village  string `json:"village"`
		District string `json:"district"`
		State    string `json:"state"`
		Code     string `json:"code"`
	}
	if err := httpx.DecodeJSON(w, r, &req, maxFleetBody); err != nil {
		f.fail(w, r, err)
		return
	}

	st, err := f.svc.CreateStation(r.Context(), p.ID, fleet.StationInput{
		Name: req.Name, Village: req.Village, District: req.District, State: req.State, Code: req.Code,
	})
	if err != nil {
		f.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, stationJSON(st))
}

func (f *Fleet) closeStation(w http.ResponseWriter, r *http.Request) {
	p, ok := requireGlobal(w, r, authz.PermStationManage)
	if !ok {
		return
	}
	id, err := stationFromPath(r)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	st, err := f.svc.CloseStation(r.Context(), p.ID, id)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, stationJSON(st))
}

func (f *Fleet) listBindings(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireGlobal(w, r, authz.PermStationManage); !ok {
		return
	}
	id, err := stationFromPath(r)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	bindings, err := f.svc.Bindings(r.Context(), id)
	if err != nil {
		f.fail(w, r, err)
		return
	}

	items := make([]any, 0, len(bindings))
	for _, b := range bindings {
		items = append(items, bindingJSON(b))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (f *Fleet) bindDevice(w http.ResponseWriter, r *http.Request) {
	p, ok := requireGlobal(w, r, authz.PermStationManage)
	if !ok {
		return
	}
	id, err := stationFromPath(r)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	var req struct {
		DeviceID string  `json:"device_id"`
		From     *string `json:"from"`
	}
	if err := httpx.DecodeJSON(w, r, &req, maxFleetBody); err != nil {
		f.fail(w, r, err)
		return
	}
	device, err := devices.ParseDeviceID(req.DeviceID)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	from, err := optionalTime(req.From)
	if err != nil {
		f.fail(w, r, err)
		return
	}

	b, err := f.svc.BindDevice(r.Context(), p.ID, id, device, from)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, bindingJSON(b))
}

func (f *Fleet) replaceDevice(w http.ResponseWriter, r *http.Request) {
	p, ok := requireGlobal(w, r, authz.PermStationManage)
	if !ok {
		return
	}
	id, err := stationFromPath(r)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	var req struct {
		DeviceID string  `json:"device_id"`
		At       *string `json:"at"`
	}
	if err := httpx.DecodeJSON(w, r, &req, maxFleetBody); err != nil {
		f.fail(w, r, err)
		return
	}
	device, err := devices.ParseDeviceID(req.DeviceID)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	at, err := optionalTime(req.At)
	if err != nil {
		f.fail(w, r, err)
		return
	}

	b, err := f.svc.ReplaceDevice(r.Context(), p.ID, id, device, at)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, bindingJSON(b))
}

func (f *Fleet) registerDevice(w http.ResponseWriter, r *http.Request) {
	p, ok := requireGlobal(w, r, authz.PermDeviceManage)
	if !ok {
		return
	}
	var req struct {
		DeviceID  string `json:"device_id"`
		Simulated *bool  `json:"simulated"`
	}
	if err := httpx.DecodeJSON(w, r, &req, maxFleetBody); err != nil {
		f.fail(w, r, err)
		return
	}
	device, err := devices.ParseDeviceID(req.DeviceID)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	if req.Simulated == nil {
		f.fail(w, r, apperr.New(apperr.KindInvalid, "simulated_required", "simulated must be given (true or false); it cannot be changed later"))
		return
	}

	d, err := f.svc.RegisterDevice(r.Context(), p.ID, device, *req.Simulated)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, deviceJSON(d))
}

func (f *Fleet) listDevices(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireGlobal(w, r, authz.PermDeviceManage); !ok {
		return
	}
	limit, err := parseLimit(r)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	after, err := parseCursor(r, "devices")
	if err != nil {
		f.fail(w, r, err)
		return
	}

	rows, err := f.svc.ListDevices(r.Context(), devices.DeviceID(after), limit+1)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = encodeCursor("devices", string(rows[limit-1].ID))
	}
	items := make([]any, 0, len(rows))
	for _, d := range rows {
		items = append(items, deviceJSON(d))
	}
	httpx.WriteJSON(w, http.StatusOK, pageJSON(items, next))
}

func (f *Fleet) getDevice(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireGlobal(w, r, authz.PermDeviceManage); !ok {
		return
	}
	id, err := deviceFromPath(r)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	d, err := f.svc.GetDevice(r.Context(), id)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, deviceJSON(d))
}

func (f *Fleet) revokeDevice(w http.ResponseWriter, r *http.Request) {
	p, ok := requireGlobal(w, r, authz.PermDeviceManage)
	if !ok {
		return
	}
	id, err := deviceFromPath(r)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	d, err := f.svc.RevokeDevice(r.Context(), p.ID, id)
	if err != nil {
		f.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, deviceJSON(d))
}
