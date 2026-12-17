package audit

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

var bg = context.Background()

var t0 = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

const station = "018f0000-0000-7000-8000-00000000000a"

type captureSink struct {
	mu     sync.Mutex
	events []Event
}

func (c *captureSink) Emit(e Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
}

func (c *captureSink) all() []Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Event(nil), c.events...)
}

func newLogger(level slog.Level) (*slog.Logger, *captureSink, *bytes.Buffer) {
	var out bytes.Buffer
	base := slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: level}))
	sink := &captureSink{}
	return slog.New(NewHandler(base.Handler(), sink, "api")), sink, &out
}

func TestHandlerCapturesAuditRecordsOnly(t *testing.T) {
	logger, sink, _ := newLogger(slog.LevelInfo)

	logger.InfoContext(bg, "audit",
		"action", "station_created", "actor", "admin-sub", "station", strings.ToUpper(station), "code", "TANZILREOTI",
		"email", "secret@example.org", "password", "hunter2")
	logger.InfoContext(bg, "something else", "action", "station_created")
	logger.WarnContext(bg, "audit", "action", "device_revoked", "device", "ESP32-S3-SIM-000001", "subject", "user-1")

	events := sink.all()
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2 (only the records with the message audit)", len(events))
	}
	e := events[0]
	if e.Action != "station_created" || e.Actor != "admin-sub" || e.Station != station || e.Source != "api" || e.At.IsZero() {
		t.Fatalf("event = %+v", e)
	}
	if len(e.Details) != 1 || e.Details["code"] != "TANZILREOTI" {
		t.Fatalf("details = %v; only the fixed keys may be kept", e.Details)
	}
	for _, v := range e.Details {
		if strings.Contains(v, "secret") || strings.Contains(v, "hunter2") {
			t.Fatalf("a private value reached the event: %v", e.Details)
		}
	}
	if events[1].Device != "ESP32-S3-SIM-000001" || events[1].Subject != "user-1" {
		t.Fatalf("second event = %+v", events[1])
	}
}

func TestAuditRecordsAreTakenWhateverTheLogLevel(t *testing.T) {
	logger, sink, out := newLogger(slog.LevelError)

	logger.InfoContext(bg, "audit", "action", "station_closed", "actor", "admin-sub")
	logger.InfoContext(bg, "ordinary info")
	logger.ErrorContext(bg, "audit", "action", "device_revoked")

	if got := len(sink.all()); got != 2 {
		t.Fatalf("events = %d, want 2: the log level must not decide what is audited", got)
	}
	printed := out.String()
	if strings.Contains(printed, "station_closed") || strings.Contains(printed, "ordinary info") {
		t.Fatalf("records below the log level must not be printed:\n%s", printed)
	}
	if !strings.Contains(printed, "device_revoked") {
		t.Fatalf("a record at the log level must still be printed:\n%s", printed)
	}
}

func TestHandlerMapsTheFields(t *testing.T) {
	logger, sink, _ := newLogger(slog.LevelInfo)

	logger.InfoContext(bg, "audit", "action", "command_issued", "actor", "a", "command", "cmd-1", "access", "acc-1", "type", "reboot", "disabled", true, "interval", 30)
	logger.InfoContext(bg, "audit", "action", "farmer_granted", "access", "acc-9", "request", "req-9")
	logger.InfoContext(bg, "audit", "action", "alert_rule_changed", "station", "not-a-uuid", "device", "bad", "metric", "rain_mm", "direction", "above", "disabled", false)

	events := sink.all()
	if len(events) != 3 {
		t.Fatalf("events = %d", len(events))
	}
	if e := events[0]; e.Target != "cmd-1" || e.Details["type"] != "reboot" || e.Details["disabled"] != "true" || len(e.Details) != 2 {
		t.Fatalf("command event = %+v (the first target key wins and unknown keys are left out)", e)
	}
	if e := events[1]; e.Target != "acc-9" {
		t.Fatalf("farmer event = %+v", e)
	}
	if e := events[2]; e.Station != "" || e.Device != "" || e.Details["metric"] != "rain_mm" || e.Details["direction"] != "above" || e.Details["disabled"] != "false" {
		t.Fatalf("alert rule event = %+v (a station that is not a UUID is not kept)", e)
	}
}

func TestHandlerSkipsRecordsWithoutAUsableAction(t *testing.T) {
	logger, sink, _ := newLogger(slog.LevelInfo)

	logger.InfoContext(bg, "audit")
	logger.InfoContext(bg, "audit", "action", "")
	logger.InfoContext(bg, "audit", "action", "Station Created")
	logger.InfoContext(bg, "audit", "action", strings.Repeat("a", 65))
	if got := len(sink.all()); got != 0 {
		t.Fatalf("events = %d, want 0", got)
	}
}

func TestHandlerCleansTextAndKeepsAttributesFromWith(t *testing.T) {
	logger, sink, _ := newLogger(slog.LevelInfo)

	logger.With("actor", "preset-actor").WithGroup("g").InfoContext(bg, "audit", "action", "x_done", "subject", "a\x00b\xffc")
	logger.InfoContext(bg, "audit", "action", "y_done", "actor", strings.Repeat("é", 300), "code", strings.Repeat("c", 500))

	events := sink.all()
	if len(events) != 2 {
		t.Fatalf("events = %d", len(events))
	}
	if events[0].Actor != "preset-actor" || events[0].Subject != "a\uFFFDb\uFFFDc" {
		t.Fatalf("first event = %+v; attributes of With must be kept and bad text cleaned", events[0])
	}
	for _, e := range events {
		if err := e.Validate(); err != nil {
			t.Fatalf("an event made by the handler must be valid: %v (%+v)", err, e)
		}
	}
	if len(events[1].Actor) > 255 || len(events[1].Details["code"]) != MaxValue {
		t.Fatalf("long text must be cut: actor %d bytes, code %d bytes", len(events[1].Actor), len(events[1].Details["code"]))
	}
}

func TestHandlerUsesTheTimeOfTheRecord(t *testing.T) {
	var out bytes.Buffer
	sink := &captureSink{}
	h := NewHandler(slog.NewJSONHandler(&out, nil), sink, "worker")

	r := slog.NewRecord(t0, slog.LevelInfo, "audit", 0)
	r.AddAttrs(slog.String("action", "command_answered"))
	if err := h.Handle(bg, r); err != nil {
		t.Fatal(err)
	}
	events := sink.all()
	if len(events) != 1 || !events[0].At.Equal(t0) || events[0].Source != "worker" {
		t.Fatalf("events = %+v", events)
	}
}

func TestEventValidation(t *testing.T) {
	good := Event{At: t0, Source: "api", Action: "station_created", Actor: "a", Station: station, Device: "ESP32-S3-SIM-000001", Details: map[string]string{"code": "X"}}
	if err := good.Validate(); err != nil {
		t.Fatalf("a valid event was rejected: %v", err)
	}

	bad := map[string]func(e *Event){
		"no time":             func(e *Event) { e.At = time.Time{} },
		"bad source":          func(e *Event) { e.Source = "API" },
		"bad action":          func(e *Event) { e.Action = "Bad" },
		"actor with NUL":      func(e *Event) { e.Actor = "a\x00" },
		"actor too long":      func(e *Event) { e.Actor = strings.Repeat("a", 256) },
		"target too long":     func(e *Event) { e.Target = strings.Repeat("a", 201) },
		"station not a UUID":  func(e *Event) { e.Station = "x" },
		"device not valid":    func(e *Event) { e.Device = "bad" },
		"too many details":    func(e *Event) { e.Details = map[string]string{}; for i := 0; i < 21; i++ { e.Details["k"+strings.Repeat("a", i)] = "v" } },
		"bad detail key":      func(e *Event) { e.Details = map[string]string{"Bad": "v"} },
		"detail value long":   func(e *Event) { e.Details = map[string]string{"k": strings.Repeat("v", 201)} },
		"detail value not UTF": func(e *Event) { e.Details = map[string]string{"k": "\xff"} },
	}
	for name, mutate := range bad {
		e := good
		e.Details = map[string]string{"code": "X"}
		mutate(&e)
		if err := e.Validate(); apperr.CodeOf(err) != "audit_event_invalid" || apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid/audit_event_invalid", name, err)
		}
	}
}

func TestMemoryStore(t *testing.T) {
	m := NewMemoryStore()
	other := "018f0000-0000-7000-8000-00000000000b"
	events := []Event{
		{At: t0, Source: "api", Action: "station_created", Actor: "a1", Station: station},
		{At: t0.Add(time.Minute), Source: "api", Action: "device_bound", Actor: "a1", Station: station, Device: "ESP32-S3-SIM-000001"},
		{At: t0.Add(2 * time.Minute), Source: "worker", Action: "command_answered", Station: other, Subject: "s1"},
		{At: t0.Add(3 * time.Minute), Source: "api", Action: "station_closed", Actor: "a2", Station: station},
	}
	if err := m.Insert(bg, events); err != nil {
		t.Fatal(err)
	}
	if err := m.Insert(bg, []Event{{Source: "api", Action: "x"}}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("an invalid event: %v", err)
	}
	if got := len(m.Records()); got != 4 {
		t.Fatalf("records = %d; a refused batch must store nothing", got)
	}

	ids := func(rs []Record, err error) []int64 {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, r := range rs {
			out = append(out, r.ID)
		}
		return out
	}
	eq := func(got []int64, want ...int64) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("got %v, want %v", got, want)
			}
		}
	}

	eq(ids(m.List(bg, Filter{}, 0, 10)), 4, 3, 2, 1)
	eq(ids(m.List(bg, Filter{Station: station}, 0, 10)), 4, 2, 1)
	eq(ids(m.List(bg, Filter{Actor: "a1"}, 0, 10)), 2, 1)
	eq(ids(m.List(bg, Filter{Action: "command_answered"}, 0, 10)), 3)
	eq(ids(m.List(bg, Filter{Subject: "s1"}, 0, 10)), 3)
	eq(ids(m.List(bg, Filter{From: t0.Add(time.Minute), To: t0.Add(3 * time.Minute)}, 0, 10)), 3, 2)
	eq(ids(m.List(bg, Filter{}, 3, 10)), 2, 1)
	eq(ids(m.List(bg, Filter{}, 0, 2)), 4, 3)
	for _, limit := range []int{0, 501} {
		if _, err := m.List(bg, Filter{}, 0, limit); apperr.CodeOf(err) != "limit_invalid" {
			t.Errorf("limit %d: %v", limit, err)
		}
	}

	n, err := m.PurgeBefore(bg, t0.Add(90*time.Second))
	if err != nil || n != 2 {
		t.Fatalf("PurgeBefore() = %d, %v", n, err)
	}
	eq(ids(m.List(bg, Filter{}, 0, 10)), 4, 3)
}

type fakePurger struct {
	before time.Time
	calls  int
}

func (f *fakePurger) PurgeBefore(_ context.Context, before time.Time) (int, error) {
	f.calls++
	f.before = before
	return 3, nil
}

func TestPurgeJob(t *testing.T) {
	p := &fakePurger{}
	job, err := PurgeJob(p, 730*24*time.Hour, clock.NewFake(t0), nil)
	if err != nil {
		t.Fatal(err)
	}
	if job.Name != "audit-purge" || job.Every != 24*time.Hour || job.Run == nil {
		t.Fatalf("job = %+v", job)
	}
	if err := job.Run(bg); err != nil {
		t.Fatal(err)
	}
	if want := t0.Add(-730 * 24 * time.Hour); p.calls != 1 || !p.before.Equal(want) {
		t.Fatalf("PurgeBefore(%v) called %d times, want %v once", p.before, p.calls, want)
	}

	if _, err := PurgeJob(p, 24*time.Hour, nil, nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("a retention under 30 days: %v", err)
	}
	if _, err := PurgeJob(nil, 365*24*time.Hour, nil, nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("no purger: %v", err)
	}
}
