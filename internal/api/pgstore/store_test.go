package pgstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/api"
	"github.com/zikriyonium/TGS/internal/authz"
	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/identity"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/stations"
	stationspg "github.com/zikriyonium/TGS/internal/stations/pgstore"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/timeseries"
	tspg "github.com/zikriyonium/TGS/internal/timeseries/pgstore"
)

var bg = context.Background()

// All data of this test lives in February 2030, which no other test uses.
var feb1 = time.Date(2030, 2, 1, 0, 0, 0, 0, time.UTC)

type env struct {
	pool     *pgxpool.Pool
	store    *Store
	stations *stationspg.Store
	series   *tspg.Store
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
	st, err := stationspg.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	series, err := tspg.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := series.EnsurePartitions(bg, feb1, 28); err != nil {
		t.Fatalf("EnsurePartitions() error = %v", err)
	}
	return &env{pool: pool, store: store, stations: st, series: series}
}

func (e *env) station(t *testing.T) stations.Station {
	t.Helper()
	id, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	suffix := randHex(t, 4)
	st := stations.Station{
		ID: id, Code: stations.StationCode("TANZILAPI" + suffix), Name: "API" + suffix,
		Village: "Village " + suffix, District: "Ballia", State: "Uttar Pradesh", CreatedAt: feb1,
	}
	if err := e.stations.Create(bg, st); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	return st
}

func (e *env) device(t *testing.T) devices.DeviceID {
	t.Helper()
	id := devices.DeviceID("ESP32-S3-API-" + randHex(t, 6))
	if _, err := e.pool.Exec(bg, `INSERT INTO devices (device_id) VALUES ($1)`, string(id)); err != nil {
		t.Fatalf("registering a device: %v", err)
	}
	return id
}

func (e *env) bind(t *testing.T, st stations.Station, dev devices.DeviceID, from time.Time) {
	t.Helper()
	if err := e.stations.BindDevice(bg, stations.Binding{StationID: st.ID, DeviceID: dev, From: from}); err != nil {
		t.Fatalf("BindDevice() error = %v", err)
	}
}

func sample(dev devices.DeviceID, boot uint32, seq uint64, at, received time.Time, temp float64) telemetry.Sample {
	return telemetry.Sample{
		Key:         telemetry.RecordKey{Device: dev, Boot: boot, Seq: seq},
		DeviceTime:  at,
		ReceivedAt:  received,
		ClockSynced: true,
		Values:      map[telemetry.Metric]float64{telemetry.MetricTemperatureC: temp},
	}
}

func aggregate(t *testing.T, dev devices.DeviceID, around time.Time, samples, expected int) telemetry.Aggregate {
	t.Helper()
	start, end := timeseries.HourWindow(around)
	return telemetry.Aggregate{
		Device: dev, Start: start, End: end, SampleCount: samples, ExpectedCount: expected,
		Completeness: float64(samples) / float64(expected), CalibrationVersions: []uint32{1},
		Metrics: map[telemetry.Metric]telemetry.MetricStats{telemetry.MetricTemperatureC: {Count: samples, Min: 20, Max: 30, Mean: 25}},
	}
}

func TestListStations(t *testing.T) {
	e := newEnv(t)
	s1, s2 := e.station(t), e.station(t)

	byIDs, err := e.store.ListStations(bg, api.StationScope{IDs: []stations.StationID{s2.ID}}, "", 10)
	if err != nil || len(byIDs) != 1 || byIDs[0].ID != s2.ID || byIDs[0].Code != s2.Code {
		t.Fatalf("by IDs = %+v, %v", byIDs, err)
	}

	none, err := e.store.ListStations(bg, api.StationScope{}, "", 10)
	if err != nil || len(none) != 0 {
		t.Fatalf("an empty scope must list nothing: %+v, %v", none, err)
	}

	all, err := e.store.ListStations(bg, api.StationScope{All: true}, "", 5000)
	if err != nil {
		t.Fatal(err)
	}
	var codes []string
	for _, st := range all {
		codes = append(codes, string(st.Code))
	}
	for i := 1; i < len(codes); i++ {
		if codes[i-1] >= codes[i] {
			t.Fatalf("stations must be ordered by code: %s before %s", codes[i-1], codes[i])
		}
	}
	for _, want := range []stations.Station{s1, s2} {
		found := false
		for _, st := range all {
			found = found || st.ID == want.ID
		}
		if !found {
			t.Fatalf("station %s is missing from the full list", want.Code)
		}
	}

	both := []stations.StationID{s1.ID, s2.ID}
	first := s1
	if s2.Code < s1.Code {
		first = s2
	}
	page, err := e.store.ListStations(bg, api.StationScope{IDs: both}, "", 1)
	if err != nil || len(page) != 1 || page[0].ID != first.ID {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	rest, err := e.store.ListStations(bg, api.StationScope{IDs: both}, string(first.Code), 10)
	if err != nil || len(rest) != 1 || rest[0].ID == first.ID {
		t.Fatalf("after the cursor = %+v, %v", rest, err)
	}

	got, err := e.store.GetStation(bg, s1.ID)
	if err != nil || got.ID != s1.ID {
		t.Fatalf("GetStation() = %+v, %v", got, err)
	}
}

func TestLatestSampleFollowsTheCurrentDeviceAndTheRecordOrder(t *testing.T) {
	e := newEnv(t)
	st := e.station(t)
	d1, d2 := e.device(t), e.device(t)
	e.bind(t, st, d1, feb1)

	empty := e.station(t)
	if _, err := e.store.LatestSample(bg, empty.ID); apperr.CodeOf(err) != "reading_not_found" {
		t.Fatalf("a station without a device: %v", err)
	}
	if _, err := e.store.LatestSample(bg, st.ID); apperr.CodeOf(err) != "reading_not_found" {
		t.Fatalf("a bound device without samples: %v", err)
	}

	day5 := feb1.AddDate(0, 0, 4).Add(6 * time.Hour)
	for _, s := range []telemetry.Sample{
		sample(d1, 1, 1, day5, day5.Add(time.Second), 20),
		sample(d1, 1, 3, day5.Add(2*time.Minute), day5.Add(2*time.Minute+time.Second), 22),
	} {
		if _, err := e.series.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}
	got, err := e.store.LatestSample(bg, st.ID)
	if err != nil || got.Key.Seq != 3 || got.Values[telemetry.MetricTemperatureC] != 22 {
		t.Fatalf("latest of the first device = %+v, %v", got, err)
	}

	// The device is replaced on day 10. A record that arrives late from the
	// old device must not matter any more.
	day10 := feb1.AddDate(0, 0, 9)
	if err := e.stations.ReplaceDevice(bg, st.ID, d2, day10); err != nil {
		t.Fatal(err)
	}
	for _, s := range []telemetry.Sample{
		sample(d2, 2, 1, day10.Add(7*time.Hour), day10.Add(7*time.Hour+time.Second), 30),
		sample(d2, 1, 99, day10.Add(8*time.Hour), day10.Add(8*time.Hour+time.Second), 31),
	} {
		if _, err := e.series.InsertSample(bg, s); err != nil {
			t.Fatal(err)
		}
	}
	got, err = e.store.LatestSample(bg, st.ID)
	if err != nil || got.Key.Device != d2 || got.Key.Boot != 2 || got.Key.Seq != 1 || got.Values[telemetry.MetricTemperatureC] != 30 {
		t.Fatalf("latest after the replacement = %+v, %v; the higher boot must win over the later clock", got, err)
	}
}

func TestHistoryAndCompletenessJoinThroughBindings(t *testing.T) {
	e := newEnv(t)
	st := e.station(t)
	d1, d2 := e.device(t), e.device(t)
	e.bind(t, st, d1, feb1)
	day10 := feb1.AddDate(0, 0, 9)
	if err := e.stations.ReplaceDevice(bg, st.ID, d2, day10); err != nil {
		t.Fatal(err)
	}

	early := feb1.AddDate(0, 0, 4).Add(6 * time.Hour)
	late := day10.Add(6 * time.Hour)
	for _, a := range []telemetry.Aggregate{
		aggregate(t, d1, early, 240, 240),
		aggregate(t, d2, late, 200, 240),
		aggregate(t, d1, late, 100, 240),
	} {
		if err := e.series.PutAggregate(bg, timeseries.GranularityHour, a); err != nil {
			t.Fatalf("PutAggregate() error = %v", err)
		}
	}

	got, err := e.store.History(bg, st.ID, timeseries.GranularityHour, feb1, feb1.AddDate(0, 0, 20), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Device != d1 || got[1].Device != d2 || got[1].SampleCount != 200 {
		t.Fatalf("history = %+v; the old device's window after the replacement must not appear", got)
	}
	if got[0].Metrics[telemetry.MetricTemperatureC].Mean != 25 || len(got[0].CalibrationVersions) != 1 {
		t.Fatalf("aggregate contents were not preserved: %+v", got[0])
	}

	limited, err := e.store.History(bg, st.ID, timeseries.GranularityHour, feb1, feb1.AddDate(0, 0, 20), 1)
	if err != nil || len(limited) != 1 || limited[0].Device != d1 {
		t.Fatalf("limit 1 = %+v, %v", limited, err)
	}

	days, err := e.store.History(bg, st.ID, timeseries.GranularityDay, feb1, feb1.AddDate(0, 0, 20), 100)
	if err != nil || len(days) != 0 {
		t.Fatalf("no daily aggregates exist: %+v, %v", days, err)
	}

	now := late.Add(3 * time.Hour)
	value, ok, err := e.store.Completeness24h(bg, st.ID, now)
	if err != nil || !ok || value < 0.8332 || value > 0.8334 {
		t.Fatalf("completeness = %v, %v, %v; want 200/240", value, ok, err)
	}
	if _, ok, err := e.store.Completeness24h(bg, st.ID, now.AddDate(0, 0, 5)); err != nil || ok {
		t.Fatalf("no aggregates in the window must give ok=false: %v, %v", ok, err)
	}
}

func TestPushTokens(t *testing.T) {
	e := newEnv(t)
	alice, bob := "user-"+randHex(t, 6), "user-"+randHex(t, 6)
	token := "fcm-" + randHex(t, 12)

	first, err := e.store.Register(bg, alice, token, "android")
	if err != nil || first.ID == "" || first.CreatedAt.IsZero() {
		t.Fatalf("Register() = %+v, %v", first, err)
	}
	again, err := e.store.Register(bg, alice, token, "android")
	if err != nil || again.ID != first.ID {
		t.Fatalf("registering the same token again = %+v, %v; want the same registration", again, err)
	}

	moved, err := e.store.Register(bg, bob, token, "android")
	if err != nil || moved.ID == first.ID {
		t.Fatalf("a token moving to another user = %+v, %v", moved, err)
	}
	if err := e.store.Delete(bg, alice, first.ID); apperr.CodeOf(err) != "push_token_not_found" {
		t.Fatalf("the previous owner must lose the token: %v", err)
	}
	if err := e.store.Delete(bg, alice, moved.ID); apperr.CodeOf(err) != "push_token_not_found" {
		t.Fatalf("a user must not delete someone else's token: %v", err)
	}
	if err := e.store.Delete(bg, bob, moved.ID); err != nil {
		t.Fatalf("Delete() own token error = %v", err)
	}
	if err := e.store.Delete(bg, bob, moved.ID); apperr.CodeOf(err) != "push_token_not_found" {
		t.Fatalf("deleting twice: %v", err)
	}

	carol := "user-" + randHex(t, 6)
	for i := 0; i < 20; i++ {
		if _, err := e.store.Register(bg, carol, fmt.Sprintf("token-%s-%d", randHex(t, 4), i), "android"); err != nil {
			t.Fatalf("token %d: %v", i, err)
		}
	}
	if _, err := e.store.Register(bg, carol, "one-too-many-"+randHex(t, 4), "android"); apperr.CodeOf(err) != "push_token_limit_reached" {
		t.Fatalf("the 21st token: %v", err)
	}
	if _, err := e.store.Register(bg, carol, "x", "ios"); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("an unsupported platform must be refused by the database: %v", err)
	}
}

func TestResolverLoadsActiveAssignments(t *testing.T) {
	e := newEnv(t)
	st := e.station(t)
	subject := "sub-" + randHex(t, 8)
	resolver, err := NewResolver(e.pool)
	if err != nil {
		t.Fatal(err)
	}

	p, err := resolver.Resolve(bg, identity.Claims{Subject: subject})
	if err != nil || p.ID != subject || len(p.Assignments) != 0 {
		t.Fatalf("a subject without assignments = %+v, %v", p, err)
	}

	for _, stmt := range []string{
		`INSERT INTO role_assignments (subject, role) VALUES ($1, 'developer')`,
		`INSERT INTO role_assignments (subject, role, station_id) VALUES ($1, 'farmer', '` + st.ID.String() + `')`,
		`INSERT INTO role_assignments (subject, role, revoked_at) VALUES ($1, 'platform_admin', now())`,
	} {
		if _, err := e.pool.Exec(bg, stmt, subject); err != nil {
			t.Fatalf("seeding assignments: %v", err)
		}
	}

	p, err = resolver.Resolve(bg, identity.Claims{Subject: subject})
	if err != nil || len(p.Assignments) != 2 {
		t.Fatalf("Resolve() = %+v, %v; the revoked assignment must be left out", p, err)
	}
	if !p.Can(authz.PermTelemetryRead, authz.Station(st.ID.String())) {
		t.Fatal("the farmer assignment must give read access to its station")
	}
	if p.Can(authz.PermUserManage, authz.Global()) {
		t.Fatal("a revoked platform admin assignment must not count")
	}
	if !p.Can(authz.PermSimulatorRun, authz.Global()) {
		t.Fatal("the developer assignment has no station and is global")
	}
}

func TestNewRejectsANilPool(t *testing.T) {
	if _, err := New(nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("New(nil) error = %v", err)
	}
	if _, err := NewResolver(nil); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("NewResolver(nil) error = %v", err)
	}
}
