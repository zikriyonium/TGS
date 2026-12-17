package api

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/zikriyonium/TGS/internal/audit"
	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/httpx"
)

// Audit serves the audit log to platform admins: GET /v1/admin/audit. Like the
// other admin endpoints it is not part of the public OpenAPI contract (see
// docs/audit.md). Routes needs the authentication middleware in front of it.
// A caller who is signed in but may not read the audit log gets 404.
type Audit struct {
	reader audit.Reader
	log    *slog.Logger
}

// NewAudit creates an Audit. A nil logger uses slog.Default().
func NewAudit(reader audit.Reader, logger *slog.Logger) (*Audit, error) {
	if reader == nil {
		return nil, apperr.New(apperr.KindInvalid, "api_config_invalid", "an audit reader is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Audit{reader: reader, log: logger}, nil
}

// Routes returns the handler of the audit endpoint.
func (a *Audit) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/admin/audit", a.list)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteError(w, apperr.New(apperr.KindNotFound, "route_not_found", "no such endpoint"))
	})
	return mux
}

func (a *Audit) fail(w http.ResponseWriter, r *http.Request, err error) {
	if status := httpx.Status(err); status >= 500 && status != http.StatusServiceUnavailable {
		a.log.ErrorContext(r.Context(), "request failed", "error", err)
	}
	httpx.WriteError(w, err)
}

func optionalRFC3339(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, apperr.New(apperr.KindInvalid, "time_invalid", "from and to must be RFC 3339 timestamps, for example 2026-12-06T00:30:00Z")
	}
	return t.UTC(), nil
}

func recordJSON(r audit.Record) map[string]any {
	out := make(map[string]any, 10)
	out["id"] = strconv.FormatInt(r.ID, 10)
	out["occurred_at"] = formatTime(r.At)
	out["source"] = r.Source
	out["action"] = r.Action
	for key, value := range map[string]string{"actor": r.Actor, "station_id": r.Station, "subject": r.Subject, "device_id": r.Device, "target": r.Target} {
		if value == "" {
			out[key] = nil
		} else {
			out[key] = value
		}
	}
	details := make(map[string]any, len(r.Details))
	for k, v := range r.Details {
		details[k] = v
	}
	out["details"] = details
	return out
}

func (a *Audit) list(w http.ResponseWriter, r *http.Request) {
	p, ok := identity.PrincipalFromContext(r.Context())
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		httpx.WriteError(w, apperr.New(apperr.KindUnauthenticated, "unauthenticated", "authentication required"))
		return
	}
	if !p.Can(authz.PermAuditRead, authz.Global()) {
		httpx.WriteError(w, apperr.New(apperr.KindNotFound, "route_not_found", "no such endpoint"))
		return
	}

	q := r.URL.Query()
	f := audit.Filter{Station: q.Get("station_id"), Actor: q.Get("actor"), Action: q.Get("action"), Subject: q.Get("subject")}
	if f.Station != "" && !uuidPattern.MatchString(f.Station) {
		a.fail(w, r, apperr.New(apperr.KindInvalid, "station_id_invalid", "station_id must be the UUID of a station"))
		return
	}
	if len(f.Actor) > 255 || len(f.Action) > 64 || len(f.Subject) > 255 {
		a.fail(w, r, apperr.New(apperr.KindInvalid, "filter_invalid", "a filter value is too long"))
		return
	}
	var err error
	if f.From, err = optionalRFC3339(q.Get("from")); err != nil {
		a.fail(w, r, err)
		return
	}
	if f.To, err = optionalRFC3339(q.Get("to")); err != nil {
		a.fail(w, r, err)
		return
	}
	if !f.From.IsZero() && !f.To.IsZero() && !f.To.After(f.From) {
		a.fail(w, r, apperr.New(apperr.KindInvalid, "time_range_invalid", "to must be after from"))
		return
	}

	limit, err := parseLimit(r)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	cursor, err := parseCursor(r, "audit")
	if err != nil {
		a.fail(w, r, err)
		return
	}
	var before int64
	if cursor != "" {
		n, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil || n < 1 {
			a.fail(w, r, errCursorInvalid())
			return
		}
		before = n
	}

	rows, err := a.reader.List(r.Context(), f, before, limit+1)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = encodeCursor("audit", strconv.FormatInt(rows[limit-1].ID, 10))
	}
	items := make([]any, 0, len(rows))
	for _, rec := range rows {
		items = append(items, recordJSON(rec))
	}

	a.log.InfoContext(r.Context(), "audit", "action", "audit_read", "actor", p.ID)
	httpx.WriteJSON(w, http.StatusOK, pageJSON(items, next))
}
