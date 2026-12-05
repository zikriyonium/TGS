package pgstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	"github.com/zikriyonium/TGS/internal/stations"
)

var bg = context.Background()

var baseTime = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func day(n int) time.Time { return baseTime.AddDate(0, 0, n) }

func testPool(t *testing.T) *pgxpool.Pool {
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
	return pool
}

func newStore(t *testing.T) (*Store, *pgxpool.Pool) {
	t.Helper()
	pool := testPool(t)
	store, err := New(pool)
	if err != nil {
		t.Fatal(err)
	}
	return store, pool
}

func randHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return strings.ToUpper(hex.EncodeToString(b))
}

func newStation(t *testing.T) stations.Station {
	t.Helper()
	id, err := stations.NewStationID(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	suffix := randHex(t, 4)
	return stations.Station{
		ID:        id,
		Code:      stations.StationCode("TANZILPG" + suffix),
		Name:      "PG" + suffix,
		Village:   "Village " + suffix,
		District:  "Ballia",
		State:     "Uttar Pradesh",
		CreatedAt: baseTime,
	}
}

func registerDevice(t *testing.T, pool *pgxpool.Pool) devices.DeviceID {
	t.Helper()
	id := devices.DeviceID("ESP32-S3-PG-" + randHex(t, 6))
	if _, err := pool.Exec(bg, `INSERT INTO devices (device_id) VALUES ($1)`, string(id)); err != nil {
		t.Fatalf("registering a device: %v", err)
	}
	return id
}

func mustCreate(t *testing.T, store *Store) stations.Station {
	t.Helper()
	st := newStation(t)
	if err := store.Create(bg, st); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	return st
}

func sameStation(a, b stations.Station) bool {
	return a.ID == b.ID && a.Code == b.Code && a.Name == b.Name && a.Village == b.Village &&
		a.District == b.District && a.State == b.State &&
		a.CreatedAt.Equal(b.CreatedAt) && a.ClosedAt.Equal(b.ClosedAt)
}

func TestCreateAndGet(t *testing.T) {
	store, _ := newStore(t)
	st := mustCreate(t, store)

	byID, err := store.GetByID(bg, st.ID)
	if err != nil || !sameStation(byID, st) {
		t.Fatalf("GetByID() = %+v, %v; want %+v", byID, err, st)
	}
	byCode, err := store.GetByCode(bg, st.Code)
	if err != nil || !sameStation(byCode, st) {
		t.Fatalf("GetByCode() = %+v, %v", byCode, err)
	}

	other := newStation(t)
	if _, err := store.GetByID(bg, other.ID); apperr.CodeOf(err) != "station_not_found" {
		t.Errorf("GetByID(unknown) error = %v", err)
	}
	if _, err := store.GetByCode(bg, "TANZILNOSUCH"); apperr.CodeOf(err) != "station_not_found" {
		t.Errorf("GetByCode(unknown) error = %v", err)
	}
}

func TestCreateRejectsInvalidStation(t *testing.T) {
	store, _ := newStore(t)
	bad := newStation(t)
	bad.Code = "bad"
	if err := store.Create(bg, bad); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("Create(invalid) error = %v, want invalid", err)
	}
}

func TestCreateConflicts(t *testing.T) {
	store, _ := newStore(t)
	first := mustCreate(t, store)

	sameID := newStation(t)
	sameID.ID = first.ID
	if err := store.Create(bg, sameID); apperr.CodeOf(err) != "station_exists" {
		t.Errorf("duplicate ID error = %v", err)
	}

	sameCode := newStation(t)
	sameCode.Code = first.Code
	if err := store.Create(bg, sameCode); apperr.CodeOf(err) != "station_code_taken" {
		t.Errorf("duplicate code error = %v", err)
	}

	sameName := newStation(t)
	sameName.Name = strings.ToUpper(first.Name)
	if err := store.Create(bg, sameName); apperr.CodeOf(err) != "station_name_taken" {
		t.Errorf("duplicate name error = %v", err)
	}

	otherDistrict := newStation(t)
	otherDistrict.Name = first.Name
	otherDistrict.District = "Mau"
	if err := store.Create(bg, otherDistrict); err != nil {
		t.Errorf("the same name in another district should be allowed: %v", err)
	}
}

func TestClosingFreesTheName(t *testing.T) {
	store, _ := newStore(t)
	old := mustCreate(t, store)
	if err := store.Close(bg, old.ID, day(5)); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	got, err := store.GetByID(bg, old.ID)
	if err != nil || !got.ClosedAt.Equal(day(5)) {
		t.Fatalf("closed station = %+v, %v", got, err)
	}

	replacement := newStation(t)
	replacement.Name = old.Name
	if err := store.Create(bg, replacement); err != nil {
		t.Fatalf("a closed station should free its name: %v", err)
	}
}

func TestBindingLifecycle(t *testing.T) {
	store, pool := newStore(t)
	s1 := mustCreate(t, store)
	s2 := mustCreate(t, store)
	devA := registerDevice(t, pool)
	devB := registerDevice(t, pool)

	if err := store.BindDevice(bg, stations.Binding{StationID: s1.ID, DeviceID: devA, From: day(1)}); err != nil {
		t.Fatalf("BindDevice() error = %v", err)
	}
	if got, err := store.StationForDevice(bg, devA, day(2)); err != nil || got != s1.ID {
		t.Fatalf("StationForDevice() = %v, %v", got, err)
	}
	if _, err := store.StationForDevice(bg, devA, day(0)); apperr.CodeOf(err) != "binding_not_found" {
		t.Errorf("before the binding: error = %v", err)
	}

	err := store.BindDevice(bg, stations.Binding{StationID: s2.ID, DeviceID: devA, From: day(3)})
	if apperr.CodeOf(err) != "binding_overlap_device" {
		t.Errorf("binding a busy device error = %v", err)
	}
	err = store.BindDevice(bg, stations.Binding{StationID: s1.ID, DeviceID: devB, From: day(3)})
	if apperr.CodeOf(err) != "binding_overlap_station" {
		t.Errorf("second device on one station error = %v", err)
	}

	if err := store.ReplaceDevice(bg, s1.ID, devB, day(10)); err != nil {
		t.Fatalf("ReplaceDevice() error = %v", err)
	}
	bs, err := store.Bindings(bg, s1.ID)
	if err != nil || len(bs) != 2 {
		t.Fatalf("Bindings() = %v, %v", bs, err)
	}
	if bs[0].DeviceID != devA || !bs[0].To.Equal(day(10)) || bs[1].DeviceID != devB || !bs[1].To.IsZero() {
		t.Fatalf("unexpected bindings after replacement: %+v", bs)
	}
	if dev, ok := stations.ActiveDevice(bs, day(5)); !ok || dev != devA {
		t.Errorf("ActiveDevice(day 5) = %v, %v", dev, ok)
	}
	if dev, ok := stations.ActiveDevice(bs, day(10)); !ok || dev != devB {
		t.Errorf("ActiveDevice(day 10) = %v, %v", dev, ok)
	}
	if _, err := store.StationForDevice(bg, devA, day(11)); apperr.CodeOf(err) != "binding_not_found" {
		t.Errorf("the replaced device should no longer resolve: %v", err)
	}
}

func TestBindingErrors(t *testing.T) {
	store, pool := newStore(t)
	st := mustCreate(t, store)
	dev := registerDevice(t, pool)

	unregistered := devices.DeviceID("ESP32-S3-PG-NOTREGISTERED")
	err := store.BindDevice(bg, stations.Binding{StationID: st.ID, DeviceID: unregistered, From: day(1)})
	if apperr.CodeOf(err) != "device_not_registered" {
		t.Errorf("unregistered device error = %v", err)
	}

	err = store.BindDevice(bg, stations.Binding{StationID: st.ID, DeviceID: dev, From: day(-1)})
	if apperr.CodeOf(err) != "binding_before_station" {
		t.Errorf("binding before the station existed error = %v", err)
	}

	missing := newStation(t)
	err = store.BindDevice(bg, stations.Binding{StationID: missing.ID, DeviceID: dev, From: day(1)})
	if apperr.CodeOf(err) != "station_not_found" {
		t.Errorf("unknown station error = %v", err)
	}

	if err := store.BindDevice(bg, stations.Binding{StationID: st.ID, DeviceID: dev, From: day(10)}); err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceDevice(bg, st.ID, dev, day(12)); apperr.CodeOf(err) != "device_already_bound" {
		t.Errorf("replacing with the same device error = %v", err)
	}
	other := registerDevice(t, pool)
	if err := store.ReplaceDevice(bg, st.ID, other, day(10)); apperr.CodeOf(err) != "binding_close_time_invalid" {
		t.Errorf("replacing at the binding start error = %v", err)
	}

	empty := mustCreate(t, store)
	if err := store.ReplaceDevice(bg, empty.ID, other, day(12)); apperr.CodeOf(err) != "binding_not_found" {
		t.Errorf("replacing on a station without a binding error = %v", err)
	}
	if err := store.ReplaceDevice(bg, missing.ID, other, day(12)); apperr.CodeOf(err) != "station_not_found" {
		t.Errorf("replacing on an unknown station error = %v", err)
	}
	if err := store.ReplaceDevice(bg, st.ID, "bad", day(12)); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("replacing with an invalid device ID error = %v", err)
	}
	if _, err := store.Bindings(bg, missing.ID); apperr.CodeOf(err) != "station_not_found" {
		t.Errorf("Bindings(unknown) error = %v", err)
	}
}

func TestCloseStationClosesItsBinding(t *testing.T) {
	store, pool := newStore(t)
	st := mustCreate(t, store)
	devA := registerDevice(t, pool)
	devB := registerDevice(t, pool)
	if err := store.BindDevice(bg, stations.Binding{StationID: st.ID, DeviceID: devA, From: day(1)}); err != nil {
		t.Fatal(err)
	}

	if err := store.Close(bg, st.ID, day(0)); apperr.CodeOf(err) != "station_close_time_invalid" {
		t.Errorf("closing before creation error = %v", err)
	}
	if err := store.Close(bg, st.ID, day(1)); apperr.CodeOf(err) != "binding_close_time_invalid" {
		t.Errorf("closing at the binding start error = %v", err)
	}
	if err := store.Close(bg, st.ID, day(20)); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := store.Close(bg, st.ID, day(21)); apperr.CodeOf(err) != "station_already_closed" {
		t.Errorf("closing twice error = %v", err)
	}

	bs, err := store.Bindings(bg, st.ID)
	if err != nil || len(bs) != 1 || !bs[0].To.Equal(day(20)) {
		t.Fatalf("closing a station must close its binding: %v, %v", bs, err)
	}
	err = store.BindDevice(bg, stations.Binding{StationID: st.ID, DeviceID: devB, From: day(22)})
	if apperr.CodeOf(err) != "station_closed" {
		t.Errorf("binding on a closed station error = %v", err)
	}

	other := mustCreate(t, store)
	if err := store.BindDevice(bg, stations.Binding{StationID: other.ID, DeviceID: devA, From: day(20)}); err != nil {
		t.Errorf("the freed device should be bindable elsewhere: %v", err)
	}
}

func TestDatabaseEnforcesDeviceExclusivityUnderConcurrency(t *testing.T) {
	store, pool := newStore(t)
	s1 := mustCreate(t, store)
	s2 := mustCreate(t, store)
	dev := registerDevice(t, pool)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, st := range []stations.Station{s1, s2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- store.BindDevice(bg, stations.Binding{StationID: st.ID, DeviceID: dev, From: day(1)})
		}()
	}
	wg.Wait()
	close(errs)

	succeeded, conflicts := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			succeeded++
		case apperr.CodeOf(err) == "binding_overlap_device":
			conflicts++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if succeeded != 1 || conflicts != 1 {
		t.Fatalf("succeeded=%d conflicts=%d, want exactly one of each", succeeded, conflicts)
	}
}

func TestCanceledContext(t *testing.T) {
	store, _ := newStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := store.GetByCode(ctx, "TANZILANY"); apperr.KindOf(err) != apperr.KindCanceled {
		t.Errorf("kind = %v, want canceled (err=%v)", apperr.KindOf(err), err)
	}
}
