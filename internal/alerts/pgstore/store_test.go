package pgstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/alerts"
	"github.com/zikriyonium/TGS/internal/devices"
	devicespg "github.com/zikriyonium/TGS/internal/devices/pgstore"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/stations"
	stationspg "github.com/zikriyonium/TGS/internal/stations/pgstore"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

var bg = context.Background()

var base = time.Date(2030, 7, 1, 10, 0, 0, 0, time.UTC)

type env struct {
	pool  *pgxpool.Pool
	store *Store
}

func randHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return strings.ToUpper(hex.EncodeToString(b))
}

func newEnv(t *testing.T) *env {
	t.Helper()
	url := os.Getenv("TGS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TGS_TEST_DATABASE_URL is not set; skipping database tests")
	}
	pool, err := postgres.Connect(bg, postgres.Options{URL: url})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	t.Cleanup(pool.Close)
	store, err := New(pool)
	if err != nil {
		t.Fatal(err)
	}
	return &env{pool: pool, store: store}
}

func (e *env) station(t *testing.T) stations.StationID {
	t.Helper()
	repo, err := stationspg.New(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	id, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	suffix := randHex(t, 4)
	err = repo.Create(bg, stations.Station{
		ID: id, Code: stations.StationCode("TANZILAL" + suffix), Name: "AL" + suffix,
		Village: "V", District: "Ballia", State: "Uttar Pradesh", CreatedAt: base.Add(-24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("creating a station: %v", err)
	}
	return id
}

func (e *env) device(t *testing.T) devices.DeviceID {
	t.Helper()
	reg, err := devicespg.New(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	id := devices.DeviceID("ESP32-S3-ALR-" + randHex(t, 6))
	if _, err := reg.Register(bg, id, true, base.Add(-24*time.Hour)); err != nil {
		t.Fatalf("registering a device: %v", err)
	}
	return id
}

func (e *env) kinds(t *testing.T, alertID string) []string {
	t.Helper()
	rows, err := e.pool.Query(bg, `SELECT kind FROM alert_events WHERE alert_id = $1::text::uuid ORDER BY id`, alertID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		out = append(out, k)
	}
	return out
}

func newAlert(st stations.StationID, dev devices.DeviceID, metric telemetry.Metric, sev alerts.Severity, at time.Time) alerts.NewAlert {
	return alerts.NewAlert{Station: st, Device: dev, Metric: metric, Direction: alerts.Below, Severity: sev, Value: 3.5, Limit: 3.6, Simulated: true, At: at}
}

func TestAlertLifecycleAgainstPostgres(t *testing.T) {
	e := newEnv(t)
	st, dev := e.station(t), e.device(t)

	if _, found, err := e.store.FindOpen(bg, st, telemetry.MetricBatteryV, alerts.Below); err != nil || found {
		t.Fatalf("FindOpen() on a station without alerts = found %v, err %v", found, err)
	}

	a, err := e.store.Raise(bg, newAlert(st, dev, telemetry.MetricBatteryV, alerts.SeverityWarning, base))
	if err != nil || a.ID == "" || !a.RaisedAt.Equal(base) || !a.Open() || a.Station != st || a.Device != dev || !a.Simulated || a.Limit != 3.6 {
		t.Fatalf("Raise() = %+v, %v", a, err)
	}
	b, err := e.store.Raise(bg, newAlert(st, dev, telemetry.MetricTemperatureC, alerts.SeverityWarning, base))
	if err != nil || b.RaisedAt.Sub(a.RaisedAt) != time.Microsecond {
		t.Fatalf("a second alert at the same instant must be a microsecond later: %+v, %v", b, err)
	}

	if _, err := e.store.Raise(bg, newAlert(st, dev, telemetry.MetricBatteryV, alerts.SeverityCritical, base.Add(time.Minute))); apperr.CodeOf(err) != "alert_exists" || apperr.KindOf(err) != apperr.KindConflict {
		t.Fatalf("a second open alert: %v", err)
	}
	unknown, _ := stations.NewStationID(nil, nil)
	if _, err := e.store.Raise(bg, newAlert(unknown, dev, telemetry.MetricBatteryV, alerts.SeverityWarning, base)); apperr.KindOf(err) == apperr.KindConflict || err == nil {
		t.Fatalf("an alert for an unknown station must be refused: %v", err)
	}

	open, found, err := e.store.FindOpen(bg, st, telemetry.MetricBatteryV, alerts.Below)
	if err != nil || !found || open.ID != a.ID {
		t.Fatalf("FindOpen() = %+v, %v, %v", open, found, err)
	}

	up, err := e.store.Update(bg, a.ID, alerts.SeverityCritical, 3.4, 3.3, base.Add(time.Minute))
	if err != nil || up.Severity != alerts.SeverityCritical || up.Limit != 3.4 || up.Value != 3.3 || !up.UpdatedAt.Equal(base.Add(time.Minute)) {
		t.Fatalf("Update() = %+v, %v", up, err)
	}
	if _, err := e.store.Update(bg, a.ID, alerts.SeverityCritical, 3.4, 3.2, base.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.Update(bg, a.ID, alerts.SeverityWarning, 3.6, 3.5, base.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}

	acked, err := e.store.Acknowledge(bg, st, a.ID, "admin-1", base.Add(4*time.Minute))
	if err != nil || !acked.AcknowledgedAt.Equal(base.Add(4*time.Minute)) || acked.AcknowledgedBy != "admin-1" {
		t.Fatalf("Acknowledge() = %+v, %v", acked, err)
	}
	again, err := e.store.Acknowledge(bg, st, a.ID, "admin-2", base.Add(time.Hour))
	if err != nil || again.AcknowledgedBy != "admin-1" || !again.AcknowledgedAt.Equal(acked.AcknowledgedAt) {
		t.Fatalf("acknowledging twice keeps the first: %+v, %v", again, err)
	}
	if _, err := e.store.Acknowledge(bg, e.station(t), a.ID, "admin-1", base); apperr.CodeOf(err) != "alert_not_found" {
		t.Fatalf("an alert of another station: %v", err)
	}
	if _, err := e.store.Acknowledge(bg, st, "00000000-0000-4000-8000-0000000000ff", "admin-1", base); apperr.CodeOf(err) != "alert_not_found" {
		t.Fatalf("an unknown alert: %v", err)
	}

	cleared, err := e.store.Clear(bg, a.ID, 3.9, base.Add(5*time.Minute))
	if err != nil || cleared.Open() || !cleared.ClearedAt.Equal(base.Add(5*time.Minute)) || cleared.Value != 3.9 {
		t.Fatalf("Clear() = %+v, %v", cleared, err)
	}
	if again, err := e.store.Clear(bg, a.ID, 4.0, base.Add(time.Hour)); err != nil || !again.ClearedAt.Equal(cleared.ClearedAt) {
		t.Fatalf("clearing twice changes nothing: %+v, %v", again, err)
	}
	if _, err := e.store.Update(bg, a.ID, alerts.SeverityWarning, 3.6, 3.5, base.Add(time.Hour)); apperr.CodeOf(err) != "alert_cleared" {
		t.Fatalf("updating a cleared alert: %v", err)
	}
	if _, err := e.store.Update(bg, "00000000-0000-4000-8000-0000000000ff", alerts.SeverityWarning, 3.6, 3.5, base); apperr.CodeOf(err) != "alert_not_found" {
		t.Fatalf("updating an unknown alert: %v", err)
	}

	want := []string{"raised", "escalated", "deescalated", "acknowledged", "cleared"}
	got := e.kinds(t, a.ID)
	if len(got) != len(want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events = %v, want %v", got, want)
		}
	}

	again2, err := e.store.Raise(bg, newAlert(st, dev, telemetry.MetricBatteryV, alerts.SeverityWarning, base.Add(time.Hour)))
	if err != nil || again2.ID == a.ID {
		t.Fatalf("after clearing, the alert can be raised again as a new one: %+v, %v", again2, err)
	}
}

func TestListAgainstPostgres(t *testing.T) {
	e := newEnv(t)
	st, dev := e.station(t), e.device(t)

	a, _ := e.store.Raise(bg, newAlert(st, dev, telemetry.MetricBatteryV, alerts.SeverityWarning, base))
	b, _ := e.store.Raise(bg, newAlert(st, dev, telemetry.MetricTemperatureC, alerts.SeverityWarning, base.Add(time.Minute)))
	c, _ := e.store.Raise(bg, newAlert(st, dev, telemetry.MetricSoilMoisturePct, alerts.SeverityWarning, base.Add(2*time.Minute)))
	if _, err := e.store.Clear(bg, b.ID, 9, base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	ids := func(list []alerts.Alert) []string {
		var out []string
		for _, x := range list {
			out = append(out, x.ID)
		}
		return out
	}
	check := func(name string, got []alerts.Alert, err error, want ...alerts.Alert) {
		t.Helper()
		if err != nil || len(got) != len(want) {
			t.Fatalf("%s = %v, %v; want %d alerts", name, ids(got), err, len(want))
		}
		for i := range want {
			if got[i].ID != want[i].ID {
				t.Fatalf("%s = %v; want %s at position %d", name, ids(got), want[i].ID, i)
			}
		}
	}

	all, err := e.store.List(bg, st, false, 10, time.Time{})
	check("all", all, err, c, b, a)
	active, err := e.store.List(bg, st, true, 10, time.Time{})
	check("active", active, err, c, a)
	older, err := e.store.List(bg, st, false, 10, c.RaisedAt)
	check("before the newest", older, err, b, a)
	one, err := e.store.List(bg, st, false, 1, time.Time{})
	check("limit 1", one, err, c)
	other, err := e.store.List(bg, e.station(t), false, 10, time.Time{})
	check("another station", other, err)

	for _, limit := range []int{0, 1001} {
		if _, err := e.store.List(bg, st, false, limit, time.Time{}); apperr.CodeOf(err) != "limit_invalid" {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}

func TestNewRejectsANilPool(t *testing.T) {
	if _, err := New(nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("New(nil) error = %v", err)
	}
}
