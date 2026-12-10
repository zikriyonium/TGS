package alerts

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

var memNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

func newStationID(t *testing.T) stations.StationID {
	t.Helper()
	id, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func raise(station stations.StationID, metric telemetry.Metric, dir Direction, sev Severity, at time.Time) NewAlert {
	return NewAlert{Station: station, Device: "ESP32-S3-MEM-000001", Metric: metric, Direction: dir, Severity: sev, Value: 3.5, Limit: 3.6, Simulated: true, At: at}
}

func TestMemoryStoreRaiseKeepsRaisedTimesStrictlyIncreasing(t *testing.T) {
	m, st := NewMemoryStore(), newStationID(t)

	a, err := m.Raise(bg, raise(st, telemetry.MetricBatteryV, Below, SeverityWarning, memNow))
	if err != nil || !a.RaisedAt.Equal(memNow) || !a.Open() || a.ID == "" {
		t.Fatalf("Raise() = %+v, %v", a, err)
	}
	b, err := m.Raise(bg, raise(st, telemetry.MetricTemperatureC, Below, SeverityWarning, memNow))
	if err != nil || b.RaisedAt.Sub(a.RaisedAt) != time.Microsecond {
		t.Fatalf("a second alert raised at the same instant must be a microsecond later: %+v, %v", b, err)
	}
	c, err := m.Raise(bg, raise(st, telemetry.MetricSoilMoisturePct, Below, SeverityWarning, memNow.Add(-time.Hour)))
	if err != nil || c.RaisedAt.Sub(b.RaisedAt) != time.Microsecond {
		t.Fatalf("a time before the latest alert must be moved forward: %+v, %v", c, err)
	}

	other := newStationID(t)
	d, err := m.Raise(bg, raise(other, telemetry.MetricBatteryV, Below, SeverityWarning, memNow))
	if err != nil || !d.RaisedAt.Equal(memNow) {
		t.Fatalf("another station is independent: %+v, %v", d, err)
	}
}

func TestMemoryStoreOneOpenAlertPerMetricAndDirection(t *testing.T) {
	m, st := NewMemoryStore(), newStationID(t)
	first, err := m.Raise(bg, raise(st, telemetry.MetricBatteryV, Below, SeverityWarning, memNow))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := m.Raise(bg, raise(st, telemetry.MetricBatteryV, Below, SeverityCritical, memNow)); apperr.CodeOf(err) != "alert_exists" || apperr.KindOf(err) != apperr.KindConflict {
		t.Fatalf("a second open alert: %v", err)
	}
	if _, err := m.Raise(bg, raise(st, telemetry.MetricBatteryV, Above, SeverityWarning, memNow)); err != nil {
		t.Fatalf("the other direction is a different alert: %v", err)
	}

	open, found, err := m.FindOpen(bg, st, telemetry.MetricBatteryV, Below)
	if err != nil || !found || open.ID != first.ID {
		t.Fatalf("FindOpen() = %+v, %v, %v", open, found, err)
	}
	if _, found, _ := m.FindOpen(bg, st, telemetry.MetricRainMM, Below); found {
		t.Fatal("there is no rain alert")
	}

	if _, err := m.Clear(bg, first.ID, 3.9, memNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := m.FindOpen(bg, st, telemetry.MetricBatteryV, Below); found {
		t.Fatal("a cleared alert is not open")
	}
	second, err := m.Raise(bg, raise(st, telemetry.MetricBatteryV, Below, SeverityWarning, memNow.Add(2*time.Hour)))
	if err != nil || second.ID == first.ID {
		t.Fatalf("after clearing, the alert can be raised again as a new one: %+v, %v", second, err)
	}
}

func TestMemoryStoreUpdateAndClear(t *testing.T) {
	m, st := NewMemoryStore(), newStationID(t)
	a, err := m.Raise(bg, raise(st, telemetry.MetricBatteryV, Below, SeverityWarning, memNow))
	if err != nil {
		t.Fatal(err)
	}

	up, err := m.Update(bg, a.ID, SeverityCritical, 3.4, 3.3, memNow.Add(time.Minute))
	if err != nil || up.Severity != SeverityCritical || up.Limit != 3.4 || up.Value != 3.3 || !up.UpdatedAt.Equal(memNow.Add(time.Minute)) {
		t.Fatalf("Update() = %+v, %v", up, err)
	}
	if _, err := m.Update(bg, a.ID, SeverityCritical, 3.4, 3.2, memNow.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Update(bg, a.ID, SeverityWarning, 3.6, 3.5, memNow.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}

	cleared, err := m.Clear(bg, a.ID, 3.9, memNow.Add(4*time.Minute))
	if err != nil || cleared.Open() || !cleared.ClearedAt.Equal(memNow.Add(4*time.Minute)) {
		t.Fatalf("Clear() = %+v, %v", cleared, err)
	}
	again, err := m.Clear(bg, a.ID, 4.0, memNow.Add(time.Hour))
	if err != nil || !again.ClearedAt.Equal(cleared.ClearedAt) {
		t.Fatalf("clearing twice changes nothing: %+v, %v", again, err)
	}
	if _, err := m.Update(bg, a.ID, SeverityWarning, 3.6, 3.5, memNow.Add(time.Hour)); apperr.CodeOf(err) != "alert_cleared" {
		t.Fatalf("updating a cleared alert: %v", err)
	}
	if _, err := m.Update(bg, "00000000-0000-4000-8000-0000000000ff", SeverityWarning, 3.6, 3.5, memNow); apperr.CodeOf(err) != "alert_not_found" {
		t.Fatalf("updating an unknown alert: %v", err)
	}
	if _, err := m.Update(bg, a.ID, "fatal", 3.6, 3.5, memNow); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("an invalid severity: %v", err)
	}

	var kinds []string
	for _, e := range m.Events() {
		kinds = append(kinds, e.Kind)
	}
	want := []string{EventRaised, EventEscalated, EventDeescalated, EventCleared}
	if len(kinds) != len(want) {
		t.Fatalf("events = %v, want %v (a change of value alone records nothing)", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("events = %v, want %v", kinds, want)
		}
	}
}

func TestMemoryStoreAcknowledge(t *testing.T) {
	m, st := NewMemoryStore(), newStationID(t)
	a, err := m.Raise(bg, raise(st, telemetry.MetricBatteryV, Below, SeverityWarning, memNow))
	if err != nil {
		t.Fatal(err)
	}

	acked, err := m.Acknowledge(bg, st, a.ID, "admin-1", memNow.Add(time.Minute))
	if err != nil || !acked.AcknowledgedAt.Equal(memNow.Add(time.Minute)) || acked.AcknowledgedBy != "admin-1" {
		t.Fatalf("Acknowledge() = %+v, %v", acked, err)
	}
	again, err := m.Acknowledge(bg, st, a.ID, "admin-2", memNow.Add(time.Hour))
	if err != nil || again.AcknowledgedBy != "admin-1" || !again.AcknowledgedAt.Equal(acked.AcknowledgedAt) {
		t.Fatalf("acknowledging twice keeps the first: %+v, %v", again, err)
	}

	if _, err := m.Acknowledge(bg, newStationID(t), a.ID, "admin-1", memNow); apperr.CodeOf(err) != "alert_not_found" {
		t.Fatalf("an alert of another station: %v", err)
	}
	if _, err := m.Acknowledge(bg, st, "00000000-0000-4000-8000-0000000000ff", "admin-1", memNow); apperr.CodeOf(err) != "alert_not_found" {
		t.Fatalf("an unknown alert: %v", err)
	}
	if _, err := m.Acknowledge(bg, st, a.ID, "", memNow); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("no user: %v", err)
	}

	count := 0
	for _, e := range m.Events() {
		if e.Kind == EventAcknowledged {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%d acknowledged events, want 1", count)
	}
}

func TestMemoryStoreList(t *testing.T) {
	m, st := NewMemoryStore(), newStationID(t)
	a, _ := m.Raise(bg, raise(st, telemetry.MetricBatteryV, Below, SeverityWarning, memNow))
	b, _ := m.Raise(bg, raise(st, telemetry.MetricTemperatureC, Below, SeverityWarning, memNow.Add(time.Minute)))
	c, _ := m.Raise(bg, raise(st, telemetry.MetricSoilMoisturePct, Below, SeverityWarning, memNow.Add(2*time.Minute)))
	if _, err := m.Clear(bg, b.ID, 9, memNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	ids := func(list []Alert) []string {
		var out []string
		for _, x := range list {
			out = append(out, x.ID)
		}
		return out
	}
	same := func(got []Alert, want ...Alert) bool {
		g := ids(got)
		if len(g) != len(want) {
			return false
		}
		for i := range want {
			if g[i] != want[i].ID {
				return false
			}
		}
		return true
	}

	all, err := m.List(bg, st, false, 10, time.Time{})
	if err != nil || !same(all, c, b, a) {
		t.Fatalf("all = %v, %v; want newest first", ids(all), err)
	}
	active, err := m.List(bg, st, true, 10, time.Time{})
	if err != nil || !same(active, c, a) {
		t.Fatalf("active = %v, %v", ids(active), err)
	}
	older, err := m.List(bg, st, false, 10, c.RaisedAt)
	if err != nil || !same(older, b, a) {
		t.Fatalf("before the newest = %v, %v", ids(older), err)
	}
	if one, err := m.List(bg, st, false, 1, time.Time{}); err != nil || !same(one, c) {
		t.Fatalf("limit 1 = %v, %v", ids(one), err)
	}
	if none, err := m.List(bg, newStationID(t), false, 10, time.Time{}); err != nil || len(none) != 0 {
		t.Fatalf("another station = %v, %v", ids(none), err)
	}
	for _, limit := range []int{0, 1001} {
		if _, err := m.List(bg, st, false, limit, time.Time{}); apperr.CodeOf(err) != "limit_invalid" {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}

func TestNewAlertValidation(t *testing.T) {
	st := newStationID(t)
	good := raise(st, telemetry.MetricBatteryV, Below, SeverityWarning, memNow)
	if err := good.Validate(); err != nil {
		t.Fatalf("a valid alert was rejected: %v", err)
	}

	bad := map[string]func(n *NewAlert){
		"no station":         func(n *NewAlert) { n.Station = stations.StationID{} },
		"invalid device":     func(n *NewAlert) { n.Device = "bad" },
		"no metric":          func(n *NewAlert) { n.Metric = "" },
		"unknown direction":  func(n *NewAlert) { n.Direction = "sideways" },
		"unknown severity":   func(n *NewAlert) { n.Severity = "fatal" },
		"value NaN":          func(n *NewAlert) { n.Value = math.NaN() },
		"limit infinite":     func(n *NewAlert) { n.Limit = math.Inf(1) },
		"no time":            func(n *NewAlert) { n.At = time.Time{} },
	}
	for name, mutate := range bad {
		n := good
		mutate(&n)
		if err := n.Validate(); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid", name, err)
		}
		if _, err := NewMemoryStore().Raise(bg, n); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: Raise() err = %v, want invalid", name, err)
		}
	}
}

func TestMemoryStoreHonoursCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m, st := NewMemoryStore(), newStationID(t)

	if _, _, err := m.FindOpen(ctx, st, telemetry.MetricBatteryV, Below); !errors.Is(err, context.Canceled) {
		t.Errorf("FindOpen() error = %v", err)
	}
	if _, err := m.Raise(ctx, raise(st, telemetry.MetricBatteryV, Below, SeverityWarning, memNow)); !errors.Is(err, context.Canceled) {
		t.Errorf("Raise() error = %v", err)
	}
	if _, err := m.List(ctx, st, false, 10, time.Time{}); !errors.Is(err, context.Canceled) {
		t.Errorf("List() error = %v", err)
	}
}
