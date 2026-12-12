package notify

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/push"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

var bg = context.Background()

var svcNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

type fakeSender struct {
	mu     sync.Mutex
	sent   []push.Message
	script map[string][]error
	calls  map[string]int
}

func newFakeSender() *fakeSender {
	return &fakeSender{script: make(map[string][]error), calls: make(map[string]int)}
}

func (f *fakeSender) Send(_ context.Context, m push.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[m.Token]++
	if errs := f.script[m.Token]; len(errs) > 0 {
		err := errs[0]
		f.script[m.Token] = errs[1:]
		if err != nil {
			return err
		}
	}
	f.sent = append(f.sent, m)
	return nil
}

func (f *fakeSender) tokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.sent {
		out = append(out, m.Token)
	}
	return out
}

func repeat(err error, n int) []error {
	out := make([]error, n)
	for i := range out {
		out[i] = err
	}
	return out
}

var errDown = apperr.New(apperr.KindUnavailable, "push_unavailable", "the push service is unavailable")

type fixture struct {
	svc    *Service
	store  *MemoryStore
	sender *fakeSender
	clk    *clock.Fake
}

func raised(kind string, at time.Time) EventRow {
	return EventRow{
		Kind: kind, At: at, AlertID: "alert-1", StationID: "S1", StationName: "Reoti",
		Metric: telemetry.MetricBatteryV, Direction: alerts.Below, Severity: alerts.SeverityWarning, Value: 3.5,
	}
}

func newFixture(t *testing.T, mutate func(*Config)) *fixture {
	t.Helper()
	store := NewMemoryStore()
	store.AddRecipient("S1", TokenRow{ID: "tok-1", Value: "token-1"})
	store.AddRecipient("S1", TokenRow{ID: "tok-2", Value: "token-2"})
	store.AddEvent(raised(alerts.EventRaised, svcNow))

	f := &fixture{store: store, sender: newFakeSender(), clk: clock.NewFake(svcNow)}
	cfg := Config{Store: store, Sender: f.sender, Clock: f.clk}
	if mutate != nil {
		mutate(&cfg)
	}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	f.svc = svc
	return f
}

func (f *fixture) run(t *testing.T) RunResult {
	t.Helper()
	res, err := f.svc.RunOnce(bg)
	if err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}
	return res
}

func TestEveryRecipientGetsTheMessageOnce(t *testing.T) {
	f := newFixture(t, nil)

	if res := f.run(t); res != (RunResult{Events: 1, Queued: 2, Sent: 2}) {
		t.Fatalf("first run = %+v", res)
	}
	got := f.sender.tokens()
	if len(got) != 2 || got[0] != "token-1" || got[1] != "token-2" {
		t.Fatalf("messages went to %v", got)
	}
	m := f.sender.sent[0]
	if m.Title != "Warning alert at Reoti" || m.Body != "Station battery is below the safe level: 3.50 V" || m.TTL != DefaultTTL || m.Data["alert_id"] != "alert-1" {
		t.Fatalf("message = %+v", m)
	}

	if res := f.run(t); res != (RunResult{}) {
		t.Fatalf("a second run must do nothing, got %+v", res)
	}
	for _, n := range f.store.Notifications() {
		if n.Status != StatusSent || n.Attempts != 1 {
			t.Fatalf("notification = %+v", n)
		}
	}
}

func TestATransientFailureIsRetriedAfterTheBackoff(t *testing.T) {
	f := newFixture(t, nil)
	f.sender.script["token-1"] = []error{errDown}

	if res := f.run(t); res != (RunResult{Events: 1, Queued: 2, Sent: 1, Retried: 1}) {
		t.Fatalf("first run = %+v", res)
	}
	if res := f.run(t); res != (RunResult{}) {
		t.Fatalf("nothing is due before the backoff has passed: %+v", res)
	}

	f.clk.Advance(Backoff(0))
	if res := f.run(t); res != (RunResult{Sent: 1}) {
		t.Fatalf("run after the backoff = %+v", res)
	}
	if calls := f.sender.calls["token-1"]; calls != 2 {
		t.Fatalf("token-1 was tried %d times, want 2", calls)
	}
	if calls := f.sender.calls["token-2"]; calls != 1 {
		t.Fatalf("token-2 must not get the message again, it was tried %d times", calls)
	}
}

func TestATokenThePushServiceRejectsIsRemoved(t *testing.T) {
	f := newFixture(t, nil)
	f.sender.script["token-1"] = []error{push.TokenInvalid()}

	if res := f.run(t); res != (RunResult{Events: 1, Queued: 2, Sent: 1, TokensRemoved: 1}) {
		t.Fatalf("run = %+v", res)
	}
	if removed := f.store.RemovedTokens(); len(removed) != 1 || removed[0] != "tok-1" {
		t.Fatalf("removed tokens = %v", removed)
	}
	if notifications := f.store.Notifications(); len(notifications) != 1 || notifications[0].TokenID != "tok-2" {
		t.Fatalf("the removed token's notification must be gone: %+v", notifications)
	}
}

func TestARefusedMessageIsNotRetried(t *testing.T) {
	f := newFixture(t, nil)
	f.sender.script["token-1"] = []error{push.Rejected("bad message")}

	if res := f.run(t); res != (RunResult{Events: 1, Queued: 2, Sent: 1, Failed: 1}) {
		t.Fatalf("run = %+v", res)
	}
	f.clk.Advance(time.Hour)
	if res := f.run(t); res != (RunResult{}) {
		t.Fatalf("a refused message must not come back: %+v", res)
	}
	if calls := f.sender.calls["token-1"]; calls != 1 {
		t.Fatalf("token-1 was tried %d times, want 1", calls)
	}
	failed := 0
	for _, n := range f.store.Notifications() {
		if n.Status == StatusFailed && n.LastError == push.CodeRejected {
			failed++
		}
	}
	if failed != 1 {
		t.Fatalf("notifications = %+v; want one failed with the code push_rejected", f.store.Notifications())
	}
}

func TestGivingUpAfterTheMaximumNumberOfAttempts(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxAttempts = 3 })
	f.sender.script["token-1"] = repeat(errDown, 10)

	f.run(t)
	f.clk.Advance(Backoff(0))
	f.run(t)
	f.clk.Advance(Backoff(1))
	res := f.run(t)
	if res.Failed != 1 || res.Retried != 0 {
		t.Fatalf("third attempt = %+v; it must give up", res)
	}

	f.clk.Advance(time.Hour)
	if res := f.run(t); res != (RunResult{}) {
		t.Fatalf("after giving up nothing is due: %+v", res)
	}
	if calls := f.sender.calls["token-1"]; calls != 3 {
		t.Fatalf("token-1 was tried %d times, want 3", calls)
	}
	for _, n := range f.store.Notifications() {
		if n.TokenID == "tok-1" && (n.Status != StatusFailed || n.Attempts != 3 || n.LastError != "gave up: push_unavailable") {
			t.Fatalf("notification = %+v", n)
		}
	}
}

func TestOldEventsAreNotNotified(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxAge = time.Hour })
	f.clk.Advance(2 * time.Hour)

	if res := f.run(t); res != (RunResult{Events: 1, Expired: 1}) {
		t.Fatalf("run = %+v", res)
	}
	if len(f.sender.tokens()) != 0 {
		t.Fatal("nothing may be sent for an event that is too old")
	}
	if res := f.run(t); res != (RunResult{}) {
		t.Fatalf("the event must not be looked at again: %+v", res)
	}
}

func TestANotificationThatBecomesStaleExpires(t *testing.T) {
	f := newFixture(t, nil)
	f.sender.script["token-1"] = []error{errDown}
	f.run(t)

	f.clk.Advance(7 * time.Hour)
	res := f.run(t)
	if res.Failed != 1 || res.Sent != 0 {
		t.Fatalf("run = %+v; a retry of an alert older than 6 hours must be dropped", res)
	}
	if calls := f.sender.calls["token-1"]; calls != 1 {
		t.Fatalf("token-1 was tried %d times, want 1", calls)
	}
	for _, n := range f.store.Notifications() {
		if n.TokenID == "tok-1" && n.LastError != "expired" {
			t.Fatalf("notification = %+v", n)
		}
	}
}

func TestOnlyRaisedAndEscalatedEventsSendNotifications(t *testing.T) {
	f := newFixture(t, nil)
	for _, kind := range []string{alerts.EventEscalated, alerts.EventDeescalated, alerts.EventCleared, alerts.EventAcknowledged} {
		f.store.AddEvent(raised(kind, svcNow))
	}

	res := f.run(t)
	if res != (RunResult{Events: 5, Queued: 4, Sent: 4}) {
		t.Fatalf("run = %+v; only the raised and the escalated event send messages", res)
	}
	escalated := 0
	for _, m := range f.sender.sent {
		if m.Data["event"] == alerts.EventEscalated {
			escalated++
			if m.Body != "Getting worse. Station battery is below the safe level: 3.50 V" {
				t.Fatalf("escalation body = %q", m.Body)
			}
		}
	}
	if escalated != 2 {
		t.Fatalf("%d escalation messages, want 2", escalated)
	}
}

func TestSimulatedEventsNeverNotify(t *testing.T) {
	store := NewMemoryStore()
	store.AddRecipient("S1", TokenRow{ID: "tok-1", Value: "token-1"})
	sim := raised(alerts.EventRaised, svcNow)
	sim.Simulated = true
	store.AddEvent(sim)

	sender := newFakeSender()
	svc, err := NewService(Config{Store: store, Sender: sender, Clock: clock.NewFake(svcNow)})
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.RunOnce(bg)
	if err != nil || res != (RunResult{}) || len(sender.tokens()) != 0 {
		t.Fatalf("run = %+v, %v, messages %v; a simulated event must be ignored completely", res, err, sender.tokens())
	}
}

func TestAStationWithoutRecipientsQueuesNothing(t *testing.T) {
	store := NewMemoryStore()
	store.AddEvent(raised(alerts.EventRaised, svcNow))
	svc, err := NewService(Config{Store: store, Sender: newFakeSender(), Clock: clock.NewFake(svcNow)})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := svc.RunOnce(bg); err != nil || res != (RunResult{Events: 1}) {
		t.Fatalf("run = %+v, %v", res, err)
	}
}

func TestBatchSizeLimitsOneRun(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.BatchSize = 1 })
	if res := f.run(t); res.Sent != 1 || res.Queued != 2 {
		t.Fatalf("first run = %+v", res)
	}
	if res := f.run(t); res.Sent != 1 {
		t.Fatalf("second run = %+v", res)
	}
}

func TestOldFinishedNotificationsArePurged(t *testing.T) {
	f := newFixture(t, nil)
	f.run(t)
	if got := len(f.store.Notifications()); got != 2 {
		t.Fatalf("notifications = %d", got)
	}

	f.clk.Advance(31 * 24 * time.Hour)
	f.run(t)
	if got := len(f.store.Notifications()); got != 0 {
		t.Fatalf("notifications = %d, want 0 after the retention period", got)
	}
}

func TestContextEndStopsTheRun(t *testing.T) {
	f := newFixture(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.svc.RunOnce(ctx); err == nil {
		t.Fatal("a cancelled context must stop the run")
	}
}

func TestBackoff(t *testing.T) {
	want := map[int]time.Duration{
		-1: time.Minute, 0: time.Minute, 1: 2 * time.Minute, 2: 4 * time.Minute, 3: 8 * time.Minute,
		4: 15 * time.Minute, 5: 15 * time.Minute, 50: 15 * time.Minute,
	}
	for attempts, d := range want {
		if got := Backoff(attempts); got != d {
			t.Errorf("Backoff(%d) = %v, want %v", attempts, got, d)
		}
	}
}

func TestNewServiceValidation(t *testing.T) {
	store, sender := NewMemoryStore(), newFakeSender()
	bad := []Config{
		{Sender: sender},
		{Store: store},
		{Store: store, Sender: sender, MaxAge: -time.Second},
		{Store: store, Sender: sender, MaxAttempts: -1},
		{Store: store, Sender: sender, BatchSize: -1},
	}
	for i, cfg := range bad {
		if _, err := NewService(cfg); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("case %d: err = %v, want invalid", i, err)
		}
	}
	svc, err := NewService(Config{Store: store, Sender: sender})
	if err != nil {
		t.Fatalf("a valid configuration was rejected: %v", err)
	}
	if job := Job(svc, 15*time.Second); job.Name != "notifications" || job.Every != 15*time.Second || job.Run == nil {
		t.Fatalf("Job() = %+v", job)
	}
}

func TestBuildMessage(t *testing.T) {
	tests := []struct {
		name  string
		p     Pending
		title string
		body  string
	}{
		{
			"frost, critical",
			Pending{Token: "t", StationName: "Reoti", EventKind: alerts.EventRaised, Severity: alerts.SeverityCritical, Metric: telemetry.MetricTemperatureC, Direction: alerts.Below, Value: -1},
			"Critical alert at Reoti", "Temperature is below the safe level: -1.0 °C",
		},
		{
			"heat, warning",
			Pending{Token: "t", StationName: "Sadar", EventKind: alerts.EventRaised, Severity: alerts.SeverityWarning, Metric: telemetry.MetricTemperatureC, Direction: alerts.Above, Value: 41.26},
			"Warning alert at Sadar", "Temperature is above the safe level: 41.3 °C",
		},
		{
			"battery",
			Pending{Token: "t", StationName: "Reoti", EventKind: alerts.EventRaised, Severity: alerts.SeverityWarning, Metric: telemetry.MetricBatteryV, Direction: alerts.Below, Value: 3.456},
			"Warning alert at Reoti", "Station battery is below the safe level: 3.46 V",
		},
		{
			"soil, escalated",
			Pending{Token: "t", StationName: "Reoti", EventKind: alerts.EventEscalated, Severity: alerts.SeverityCritical, Metric: telemetry.MetricSoilMoisturePct, Direction: alerts.Below, Value: 9},
			"Critical alert at Reoti", "Getting worse. Soil moisture is below the safe level: 9.0%",
		},
		{
			"unknown metric",
			Pending{Token: "t", StationName: "Reoti", EventKind: alerts.EventRaised, Severity: alerts.SeverityInfo, Metric: "wind_kmh", Direction: alerts.Above, Value: 5},
			"Info alert at Reoti", "wind_kmh is above the safe level: 5.0",
		},
	}
	for _, tt := range tests {
		m := BuildMessage(tt.p)
		if m.Title != tt.title || m.Body != tt.body || m.Token != "t" || m.TTL != DefaultTTL {
			t.Errorf("%s: %+v, want title %q body %q", tt.name, m, tt.title, tt.body)
		}
	}

	p := Pending{Token: "secret-token", AlertID: "a1", StationID: "s1", StationName: "Reoti", EventKind: alerts.EventRaised,
		Severity: alerts.SeverityWarning, Metric: telemetry.MetricBatteryV, Direction: alerts.Below, Value: 3.5}
	m := BuildMessage(p)
	for k, v := range map[string]string{"type": "alert", "event": "raised", "alert_id": "a1", "station_id": "s1", "severity": "warning", "metric": "battery_v"} {
		if m.Data[k] != v {
			t.Errorf("Data[%q] = %q, want %q", k, m.Data[k], v)
		}
	}
	if m.Title == "secret-token" || m.Body == "secret-token" {
		t.Error("the token must not appear in the text")
	}
	for _, v := range m.Data {
		if v == "secret-token" {
			t.Error("the token must not appear in the data")
		}
	}
}

func TestNotifies(t *testing.T) {
	for kind, want := range map[string]bool{
		alerts.EventRaised: true, alerts.EventEscalated: true, alerts.EventDeescalated: false,
		alerts.EventCleared: false, alerts.EventAcknowledged: false, "": false,
	} {
		if Notifies(kind) != want {
			t.Errorf("Notifies(%q) = %v, want %v", kind, !want, want)
		}
	}
}
