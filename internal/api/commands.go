package api

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/commands"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
	"github.com/zikriyonium/TGS/internal/stations"
)

const maxCommandBody = 2048

// Commands serves the endpoints with which a station admin sends commands to
// the device of a station. Like the other admin endpoints they are not part
// of the public OpenAPI contract (see api/admin-endpoints.md). Routes needs
// the authentication middleware in front of it.
type Commands struct {
	svc    *commands.Service
	reader Reader
	log    *slog.Logger
}

// NewCommands creates a Commands. A nil logger uses slog.Default().
func NewCommands(svc *commands.Service, reader Reader, logger *slog.Logger) (*Commands, error) {
	if svc == nil || reader == nil {
		return nil, apperr.New(apperr.KindInvalid, "api_config_invalid", "the commands service and a reader are required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Commands{svc: svc, reader: reader, log: logger}, nil
}

// Routes returns the handler of the command endpoints.
func (c *Commands) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/stations/{stationId}/commands", c.issue)
	mux.HandleFunc("GET /v1/stations/{stationId}/commands", c.list)
	mux.HandleFunc("GET /v1/stations/{stationId}/commands/{commandId}", c.get)
	mux.HandleFunc("POST /v1/stations/{stationId}/commands/{commandId}/cancel", c.cancel)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteError(w, apperr.New(apperr.KindNotFound, "route_not_found", "no such endpoint"))
	})
	return mux
}

func (c *Commands) fail(w http.ResponseWriter, r *http.Request, err error) {
	if status := httpx.Status(err); status >= 500 && status != http.StatusServiceUnavailable {
		c.log.ErrorContext(r.Context(), "request failed", "error", err)
	}
	httpx.WriteError(w, err)
}

// authorise resolves the station and checks that the caller may send commands
// to it. A station the caller may not see is 404; one they can see but may not
// command is 403.
func (c *Commands) authorise(w http.ResponseWriter, r *http.Request) (authz.Principal, stations.Station, bool) {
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
	if !p.Can(authz.PermCommandIssue, authz.Station(id.String())) {
		c.fail(w, r, apperr.New(apperr.KindPermissionDenied, "permission_denied", "you may not send commands to this station"))
		return authz.Principal{}, stations.Station{}, false
	}
	st, err := c.reader.GetStation(r.Context(), id)
	if err != nil {
		c.fail(w, r, err)
		return authz.Principal{}, stations.Station{}, false
	}
	return p, st, true
}

func commandJSON(cmd commands.Command) map[string]any {
	out := make(map[string]any, 11)
	out["id"] = cmd.ID
	out["device_id"] = string(cmd.Device)
	out["seq"] = cmd.Seq
	out["type"] = string(cmd.Type)
	out["params"] = cmd.Params
	out["status"] = string(cmd.Status)
	out["attempts"] = cmd.Attempts
	out["created_at"] = formatTime(cmd.CreatedAt)
	out["expires_at"] = formatTime(cmd.ExpiresAt)

	optional := func(key string, t time.Time) {
		if t.IsZero() {
			out[key] = nil
		} else {
			out[key] = formatTime(t)
		}
	}
	optional("sent_at", cmd.SentAt)
	optional("answered_at", cmd.AckedAt)
	if cmd.Detail == "" {
		out["detail"] = nil
	} else {
		out["detail"] = cmd.Detail
	}
	return out
}

func (c *Commands) issue(w http.ResponseWriter, r *http.Request) {
	p, st, ok := c.authorise(w, r)
	if !ok {
		return
	}
	var req struct {
		Type       string         `json:"type"`
		Params     map[string]any `json:"params"`
		TTLSeconds *int           `json:"ttl_seconds"`
	}
	if err := httpx.DecodeJSON(w, r, &req, maxCommandBody); err != nil {
		c.fail(w, r, err)
		return
	}

	var ttl time.Duration
	if req.TTLSeconds != nil {
		if *req.TTLSeconds < int(commands.MinTTL/time.Second) || *req.TTLSeconds > int(commands.MaxTTL/time.Second) {
			c.fail(w, r, apperr.New(apperr.KindInvalid, "command_ttl_invalid", "ttl_seconds must be from 30 to 86400"))
			return
		}
		ttl = time.Duration(*req.TTLSeconds) * time.Second
	}

	cmd, err := c.svc.Issue(r.Context(), p.ID, st.ID, commands.Type(req.Type), req.Params, ttl)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, commandJSON(cmd))
}

func (c *Commands) list(w http.ResponseWriter, r *http.Request) {
	_, st, ok := c.authorise(w, r)
	if !ok {
		return
	}
	limit, err := parseLimit(r)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	cursor, err := parseCursor(r, "commands")
	if err != nil {
		c.fail(w, r, err)
		return
	}
	var before int64
	if cursor != "" {
		n, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || n < 1 {
			c.fail(w, r, errCursorInvalid())
			return
		}
		before = n
	}

	rows, err := c.svc.List(r.Context(), st.ID, before, limit+1)
	if err != nil {
		c.fail(w, r, err)
		return
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = encodeCursor("commands", strconv.FormatInt(rows[limit-1].RowID, 10))
	}
	items := make([]any, 0, len(rows))
	for _, cmd := range rows {
		items = append(items, commandJSON(cmd))
	}
	httpx.WriteJSON(w, http.StatusOK, pageJSON(items, next))
}

func (c *Commands) get(w http.ResponseWriter, r *http.Request) {
	_, st, ok := c.authorise(w, r)
	if !ok {
		return
	}
	cmd, err := c.svc.Get(r.Context(), st.ID, r.PathValue("commandId"))
	if err != nil {
		c.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, commandJSON(cmd))
}

func (c *Commands) cancel(w http.ResponseWriter, r *http.Request) {
	p, st, ok := c.authorise(w, r)
	if !ok {
		return
	}
	cmd, err := c.svc.Cancel(r.Context(), p.ID, st.ID, r.PathValue("commandId"))
	if err != nil {
		c.fail(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, commandJSON(cmd))
}
