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
	alertspg "github.com/zikriyonium/TGS/internal/alerts/pgstore"
	apipg "github.com/zikriyonium/TGS/internal/api/pgstore"
	"github.com/zikriyonium/TGS/internal/devices"
	devicespg "github.com/zikriyonium/TGS/internal/devices/pgstore"
	"github.com/zikriyonium/TGS/internal/notify"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/stations"
	stationspg "github.com/zikriyonium/TGS/internal/stations/pgstore"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

var bg = context.Background()

var base = time.Date(2030, 8, 1, 10, 0, 0, 0, time.UTC)

type env struct {
	pool   *pgxpool.Pool
	store  *Store
	alerts *alertspg.Store
	tokens *apipg.Store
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
	alertStore, err := alertspg.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	tokenStore, err := apipg.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	return &env{pool: pool, store: store, alerts: alertStore, tokens: tokenStore}
}

type scenario struct {
	station     stations.StationID
	stationName string
	device      devices.DeviceID

	// token value and ID by who owns it
	values map[string]string
	ids    map[string]string
}

// scenario creates a station with a farmer, a station admin, a user of
// another station, a developer and a farmer whose access was revoked, each
// with one push token.
func (e *env) scenario(t *testing.T) *scenario {
	t.Helper()
	suffix := randHex(t, 4)

	repo, err := stationspg.New(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	id, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	sc := &scenario{station: id, stationName: "NT" + suffix, values: map[string]string{}, ids: map[string]string{}}
	err = repo.Create(bg, stations.Station{
		ID: id, Code: stations.StationCode("TANZILNT" + suffix), Name: sc.stationName,
		Village: "V", District: "Ballia", State: "Uttar Pradesh", CreatedAt: base.Add(-24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("creating a station: %v", err)
	}
	other, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = repo.Create(bg, stations.Station{
		ID: other, Code: stations.StationCode("TANZILNO" + suffix), Name: "NO" + suffix,
		Village: "V", District: "Mau", State: "Uttar Pradesh", CreatedAt: base.Add(-24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("creating a second station: %v", err)
	}

	reg, err := devicespg.New(e.pool)
	if err != nil {
		t.Fatal(err)
	}
	sc.device = devices.DeviceID("ESP32-S3-NTF-" + suffix)
	if _, err := reg.Register(bg, sc.device, false, base.Add(-24*time.Hour)); err != nil {
		t.Fatalf("registering a device: %v", err)
	}

	users := []struct {
		who, role string
		station   *stations.StationID
		revoked   bool
	}{
		{"farmer", "farmer", &id, false},
		{"admin", "station_admin", &id, false},
		{"neighbour", "farmer", &other, false},
		{"developer", "developer", nil, false},
		{"former", "farmer", &id, true},
	}
	for _, u := range users {
		subject := "user-" + u.who + "-" + suffix
		var stationArg any
		if u.station != nil {
			stationArg = u.station.String()
		}
		revoked := "NULL"
		if u.revoked {
			revoked = "now()"
		}
		_, err := e.pool.Exec(bg, `INSERT INTO role_assignments (subject, role, station_id, revoked_at) VALUES ($1, $2, $3::text::uuid, `+revoked+`)`, subject, u.role, stationArg)
		if err != nil {
			t.Fatalf("assigning a role: %v", err)
		}
		value := "token-" + u.who + "-" + suffix
		reg, err := e.tokens.Register(bg, subject, value, "android")
		if err != nil {
			t.Fatalf("registering a push token: %v", err)
		}
		sc.values[u.who], sc.ids[u.who] = value, reg.ID
	}
	return sc
}

func (e *env) raise(t *testing.T, sc *scenario, metric telemetry.Metric, simulated bool) alerts.Alert {
	t.Helper()
	a, err := e.alerts.Raise(bg, alerts.NewAlert{
		Station: sc.station, Device: sc.device, Metric: metric, Direction: alerts.Below, Severity: alerts.SeverityWarning,
		Value: 3.5, Limit: 3.6, Simulated: simulated, At: base,
	})
	if err != nil {
		t.Fatalf("Raise() error = %v", err)
	}
	return a
}

// recipients returns, for the given alert, the owners of the tokens that got a
// notification and the kind of the event, as "owner/kind".
func (e *env) recipients(t *testing.T, sc *scenario, alertID string) []string {
	t.Helper()
	rows, err := e.pool.Query(bg, `
		SELECT t.token, ev.kind
		FROM notifications n
		JOIN alert_events ev ON ev.id = n.event_id
		JOIN push_tokens t ON t.id = n.push_token_id
		WHERE ev.alert_id = $1::text::uuid
		ORDER BY ev.id, t.token`, alertID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	owner := make(map[string]string)
	for who, value := range sc.values {
		owner[value] = who
	}
	var out []string
	for rows.Next() {
		var token, kind string
		if err := rows.Scan(&token, &kind); err != nil {
			t.Fatal(err)
		}
		out = append(out, owner[token]+"/"+kind)
	}
	return out
}

func (e *env) processed(t *testing.T, alertID string) (processed, total int) {
	t.Helper()
	err := e.pool.QueryRow(bg, `
		SELECT count(*) FILTER (WHERE fanned_out_at IS NOT NULL), count(*)
		FROM alert_events WHERE alert_id = $1::text::uuid`, alertID).Scan(&processed, &total)
	if err != nil {
		t.Fatal(err)
	}
	return processed, total
}

func TestFanOutNotifiesTheRightPeopleOnce(t *testing.T) {
	e := newEnv(t)
	sc := e.scenario(t)

	a := e.raise(t, sc, telemetry.MetricBatteryV, false)
	if _, err := e.alerts.Update(bg, a.ID, alerts.SeverityCritical, 3.4, 3.3, base.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.alerts.Acknowledge(bg, sc.station, a.ID, "admin-1", base.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.alerts.Clear(bg, a.ID, 3.9, base.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	sim := e.raise(t, sc, telemetry.MetricTemperatureC, true)

	now := base.Add(5 * time.Minute)
	if _, err := e.store.FanOut(bg, now, time.Hour, 1000); err != nil {
		t.Fatalf("FanOut() error = %v", err)
	}

	got := e.recipients(t, sc, a.ID)
	want := []string{"admin/raised", "farmer/raised", "admin/escalated", "farmer/escalated"}
	if len(got) != len(want) {
		t.Fatalf("recipients = %v, want %v (not the neighbour, the developer, the former farmer, and nothing for acknowledged or cleared)", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("recipients = %v, want %v", got, want)
		}
	}

	if processed, total := e.processed(t, a.ID); processed != total || total != 4 {
		t.Fatalf("processed %d of %d events of the alert, want 4 of 4", processed, total)
	}
	if processed, total := e.processed(t, sim.ID); processed != 0 || total != 1 {
		t.Fatalf("processed %d of %d events of the simulated alert, want 0 of 1", processed, total)
	}
	if got := e.recipients(t, sc, sim.ID); len(got) != 0 {
		t.Fatalf("a simulated alert must notify nobody: %v", got)
	}

	again, err := e.store.FanOut(bg, now, time.Hour, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if again.Queued != 0 {
		t.Fatalf("a second fan-out queued %d notifications, want 0", again.Queued)
	}
	if got := e.recipients(t, sc, a.ID); len(got) != 4 {
		t.Fatalf("recipients after a second fan-out = %v", got)
	}
}

func TestFanOutSkipsOldEvents(t *testing.T) {
	e := newEnv(t)
	sc := e.scenario(t)
	a := e.raise(t, sc, telemetry.MetricBatteryV, false)

	res, err := e.store.FanOut(bg, base.Add(10*time.Hour), time.Hour, 1000)
	if err != nil || res.Expired < 1 {
		t.Fatalf("FanOut() = %+v, %v; the old event must count as expired", res, err)
	}
	if got := e.recipients(t, sc, a.ID); len(got) != 0 {
		t.Fatalf("an old event must notify nobody: %v", got)
	}
	if processed, total := e.processed(t, a.ID); processed != 1 || total != 1 {
		t.Fatalf("processed %d of %d, want 1 of 1", processed, total)
	}
}

func TestDeliveryBookkeeping(t *testing.T) {
	e := newEnv(t)
	sc := e.scenario(t)
	a := e.raise(t, sc, telemetry.MetricBatteryV, false)
	now := base.Add(time.Minute)
	if _, err := e.store.FanOut(bg, now, time.Hour, 1000); err != nil {
		t.Fatal(err)
	}

	mine := func(at time.Time) map[string]notify.Pending {
		t.Helper()
		due, err := e.store.Due(bg, at, 1000)
		if err != nil {
			t.Fatal(err)
		}
		out := make(map[string]notify.Pending)
		for _, p := range due {
			if p.StationID == sc.station.String() {
				out[p.Token] = p
			}
		}
		return out
	}

	due := mine(now)
	farmer, admin := due[sc.values["farmer"]], due[sc.values["admin"]]
	if len(due) != 2 || farmer.ID == 0 || admin.ID == 0 {
		t.Fatalf("due = %+v, want the farmer and the admin", due)
	}
	if farmer.StationName != sc.stationName || farmer.Metric != telemetry.MetricBatteryV || farmer.Direction != alerts.Below ||
		farmer.Severity != alerts.SeverityWarning || farmer.Value != 3.5 || farmer.EventKind != alerts.EventRaised ||
		farmer.Attempts != 0 || farmer.AlertID != a.ID || !farmer.EventAt.Equal(base) || farmer.TokenID != sc.ids["farmer"] {
		t.Fatalf("pending notification = %+v", farmer)
	}
	if got := mine(now.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("nothing is due before the notifications were created: %+v", got)
	}

	if err := e.store.MarkSent(bg, farmer.ID, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := mine(now); len(got) != 1 {
		t.Fatalf("a sent notification must not be due again: %+v", got)
	}

	if err := e.store.MarkRetry(bg, admin.ID, now.Add(10*time.Minute), strings.Repeat("e", 500)); err != nil {
		t.Fatalf("MarkRetry() error = %v (the reason must be cut to fit)", err)
	}
	if got := mine(now.Add(9 * time.Minute)); len(got) != 0 {
		t.Fatalf("a retry is not due before its time: %+v", got)
	}
	retried := mine(now.Add(10 * time.Minute))[sc.values["admin"]]
	if retried.ID != admin.ID || retried.Attempts != 1 {
		t.Fatalf("after a retry = %+v, want one attempt", retried)
	}

	if err := e.store.MarkFailed(bg, admin.ID, now.Add(11*time.Minute), "gave up"); err != nil {
		t.Fatal(err)
	}
	if got := mine(now.Add(time.Hour)); len(got) != 0 {
		t.Fatalf("a failed notification must not be due: %+v", got)
	}

	var status string
	var attempts int
	var finished *time.Time
	err := e.pool.QueryRow(bg, `SELECT status, attempts, finished_at FROM notifications WHERE id = $1`, admin.ID).Scan(&status, &attempts, &finished)
	if err != nil || status != "failed" || attempts != 2 || finished == nil {
		t.Fatalf("stored notification = %s, %d attempts, finished %v (%v)", status, attempts, finished, err)
	}

	// Marking a finished notification again changes nothing.
	if err := e.store.MarkSent(bg, admin.ID, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := e.pool.QueryRow(bg, `SELECT status FROM notifications WHERE id = $1`, admin.ID).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("a failed notification must stay failed, got %s (%v)", status, err)
	}

	purged, err := e.store.PurgeFinishedBefore(bg, now.Add(time.Hour))
	if err != nil || purged < 2 {
		t.Fatalf("PurgeFinishedBefore() = %d, %v; want at least the two finished notifications", purged, err)
	}
	if got := e.recipients(t, sc, a.ID); len(got) != 0 {
		t.Fatalf("purged notifications are gone: %v", got)
	}
}

func TestDeleteTokenRemovesItsNotifications(t *testing.T) {
	e := newEnv(t)
	sc := e.scenario(t)
	a := e.raise(t, sc, telemetry.MetricBatteryV, false)
	if _, err := e.store.FanOut(bg, base.Add(time.Minute), time.Hour, 1000); err != nil {
		t.Fatal(err)
	}
	if got := e.recipients(t, sc, a.ID); len(got) != 2 {
		t.Fatalf("recipients = %v", got)
	}

	if err := e.store.DeleteToken(bg, sc.ids["farmer"]); err != nil {
		t.Fatalf("DeleteToken() error = %v", err)
	}
	got := e.recipients(t, sc, a.ID)
	if len(got) != 1 || got[0] != "admin/raised" {
		t.Fatalf("recipients after deleting the farmer's token = %v", got)
	}
	if err := e.store.DeleteToken(bg, sc.ids["farmer"]); err != nil {
		t.Fatalf("deleting a token twice must not fail: %v", err)
	}
}

func TestLimitsAreValidated(t *testing.T) {
	e := newEnv(t)
	for _, limit := range []int{0, 1001} {
		if _, err := e.store.FanOut(bg, base, time.Hour, limit); apperr.CodeOf(err) != "limit_invalid" {
			t.Errorf("FanOut(limit %d) = %v", limit, err)
		}
		if _, err := e.store.Due(bg, base, limit); apperr.CodeOf(err) != "limit_invalid" {
			t.Errorf("Due(limit %d) = %v", limit, err)
		}
	}
	if _, err := New(nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("New(nil) error = %v", err)
	}
}
