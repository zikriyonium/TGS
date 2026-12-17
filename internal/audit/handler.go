package audit

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// detailKeys are the only attributes besides the ones with a column that are
// kept, as details.
var detailKeys = []string{"code", "direction", "disabled", "metric", "simulated", "status", "type"}

// targetKeys are the attributes that name the object an action concerns; the
// first one that is present is kept as the target.
var targetKeys = []string{"command", "access", "request", "invite"}

// clean makes s valid UTF-8 without NUL characters and at most limit bytes
// long, cutting only between characters.
func clean(s string, limit int) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", "\uFFFD"), "\uFFFD")
	if len(s) <= limit {
		return s
	}
	s = s[:limit]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// eventFromRecord reads an audit event from a log record. It reports false
// when the record has no usable action.
func eventFromRecord(source string, preset []slog.Attr, r slog.Record) (Event, bool) {
	values := make(map[string]string)
	add := func(a slog.Attr) bool {
		v := a.Value.Resolve()
		if v.Kind() != slog.KindGroup {
			values[a.Key] = v.String()
		}
		return true
	}
	for _, a := range preset {
		add(a)
	}
	r.Attrs(add)

	action := values["action"]
	if !actionPattern.MatchString(action) {
		return Event{}, false
	}

	e := Event{
		At:      r.Time,
		Source:  source,
		Action:  action,
		Actor:   clean(values["actor"], 255),
		Subject: clean(values["subject"], 255),
	}
	if e.At.IsZero() {
		e.At = time.Now()
	}
	e.At = e.At.UTC()

	if station := values["station"]; uuidPattern.MatchString(station) {
		e.Station = strings.ToLower(station)
	}
	if device := values["device"]; devicePattern.MatchString(device) {
		e.Device = device
	}
	for _, key := range targetKeys {
		if v := values[key]; v != "" {
			e.Target = clean(v, 200)
			break
		}
	}

	e.Details = make(map[string]string)
	for _, key := range detailKeys {
		if v, ok := values[key]; ok {
			e.Details[key] = clean(v, MaxValue)
		}
	}
	return e, true
}

// Handler is a slog.Handler that passes every record on to another handler
// and also hands the records with the message "audit" to a Sink.
//
// Audit records are taken even when the next handler would drop them because
// of its level: the log level must not decide whether something is audited.
type Handler struct {
	next   slog.Handler
	sink   Sink
	source string
	attrs  []slog.Attr
}

var _ slog.Handler = (*Handler)(nil)

// NewHandler wraps next. source names the process: api or worker.
func NewHandler(next slog.Handler, sink Sink, source string) *Handler {
	return &Handler{next: next, sink: sink, source: source}
}

// Enabled implements slog.Handler.
func (h *Handler) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo || h.next.Enabled(ctx, level)
}

// Handle implements slog.Handler.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "audit" {
		if e, ok := eventFromRecord(h.source, h.attrs, r); ok {
			h.sink.Emit(e)
		}
	}
	if h.next.Enabled(ctx, r.Level) {
		return h.next.Handle(ctx, r)
	}
	return nil
}

// WithAttrs implements slog.Handler.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &Handler{
		next:   h.next.WithAttrs(attrs),
		sink:   h.sink,
		source: h.source,
		attrs:  append(slices.Clone(h.attrs), attrs...),
	}
}

// WithGroup implements slog.Handler.
func (h *Handler) WithGroup(name string) slog.Handler {
	return &Handler{next: h.next.WithGroup(name), sink: h.sink, source: h.source, attrs: h.attrs}
}
