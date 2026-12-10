package fleet_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	devicespg "github.com/zikriyonium/TGS/internal/devices/pgstore"
	"github.com/zikriyonium/TGS/internal/fleet"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/platform/postgres"
	stationspg "github.com/zikriyonium/TGS/internal/stations/pgstore"
)

var bg = context.Background()

func TestFleetAgainstPostgres(t *testing.T) {
	url := os.Getenv("TGS_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TGS_TEST_DATABASE_URL is not set; skipping database tests")
	}
	pool, err := postgres.Connect(bg, postgres.Options{URL: url})
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	t.Cleanup(pool.Close)

	stationStore, err := stationspg.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	deviceStore, err := devicespg.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(time.Date(2030, 5, 1, 10, 0, 0, 0, time.UTC))
	svc, err := fleet.NewService(fleet.Deps{Stations: stationStore, Devices: deviceStore, Clock: clk})
	if err != nil {
		t.Fatal(err)
	}

	raw := make([]byte, 4)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	suffix := strings.ToUpper(hex.EncodeToString(raw))

	st, err := svc.CreateStation(bg, "admin-1", fleet.StationInput{Name: "Fl" + suffix, Village: "Village", District: "Ballia", State: "Uttar Pradesh"})
	if err != nil || string(st.Code) != "TANZILFL"+suffix {
		t.Fatalf("CreateStation() = %+v, %v", st, err)
	}
	if _, err := svc.CreateStation(bg, "admin-1", fleet.StationInput{Name: "Fl" + suffix, Village: "Village", District: "Mau", State: "Uttar Pradesh"}); apperr.CodeOf(err) != "station_code_taken" {
		t.Fatalf("the same code again: %v", err)
	}

	d1 := devices.DeviceID("ESP32-S3-FLT-" + suffix + "A")
	d2 := devices.DeviceID("ESP32-S3-FLT-" + suffix + "B")
	for _, d := range []devices.DeviceID{d1, d2} {
		if _, err := svc.RegisterDevice(bg, "admin-1", d, true); err != nil {
			t.Fatalf("RegisterDevice(%s) error = %v", d, err)
		}
	}
	if _, err := svc.RegisterDevice(bg, "admin-1", d1, true); apperr.CodeOf(err) != "device_exists" {
		t.Fatalf("registering twice: %v", err)
	}

	if _, err := svc.BindDevice(bg, "admin-1", st.ID, devices.DeviceID("ESP32-S3-FLT-"+suffix+"Z"), time.Time{}); apperr.CodeOf(err) != "device_not_registered" {
		t.Fatalf("an unregistered device: %v", err)
	}
	first, err := svc.BindDevice(bg, "admin-1", st.ID, d1, time.Time{})
	if err != nil || !first.From.Equal(clk.Now()) {
		t.Fatalf("BindDevice() = %+v, %v", first, err)
	}
	if _, err := svc.BindDevice(bg, "admin-1", st.ID, d2, time.Time{}); apperr.CodeOf(err) != "binding_overlap_station" {
		t.Fatalf("a second device at the same station: %v", err)
	}

	clk.Advance(time.Hour)
	second, err := svc.ReplaceDevice(bg, "admin-1", st.ID, d2, time.Time{})
	if err != nil || second.DeviceID != d2 {
		t.Fatalf("ReplaceDevice() = %+v, %v", second, err)
	}
	history, err := svc.Bindings(bg, st.ID)
	if err != nil || len(history) != 2 || !history[0].To.Equal(second.From) || !history[1].To.IsZero() {
		t.Fatalf("history = %+v, %v", history, err)
	}

	clk.Advance(time.Minute)
	rev, err := svc.RevokeDevice(bg, "admin-1", d1)
	if err != nil || !rev.Revoked() {
		t.Fatalf("RevokeDevice() = %+v, %v", rev, err)
	}

	clk.Advance(time.Minute)
	closed, err := svc.CloseStation(bg, "admin-1", st.ID)
	if err != nil || closed.ClosedAt.IsZero() {
		t.Fatalf("CloseStation() = %+v, %v", closed, err)
	}
	history, err = svc.Bindings(bg, st.ID)
	if err != nil || len(history) != 2 || history[1].To.IsZero() {
		t.Fatalf("closing a station must end its open binding: %+v, %v", history, err)
	}
	if _, err := svc.CloseStation(bg, "admin-1", st.ID); apperr.CodeOf(err) != "station_already_closed" {
		t.Fatalf("closing twice: %v", err)
	}
}
