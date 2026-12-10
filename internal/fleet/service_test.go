package fleet

import (
	"context"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/stations"
)

var bg = context.Background()

var testNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

type fixture struct {
	svc  *Service
	repo *stations.MemoryRepository
	reg  *devices.MemoryRegistry
	clk  *clock.Fake
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		repo: stations.NewMemoryRepository(),
		reg:  devices.NewMemoryRegistry(),
		clk:  clock.NewFake(testNow),
	}
	svc, err := NewService(Deps{Stations: f.repo, Devices: f.reg, Clock: f.clk})
	if err != nil {
		t.Fatal(err)
	}
	f.svc = svc
	return f
}

func (f *fixture) station(t *testing.T, name, district string) stations.Station {
	t.Helper()
	st, err := f.svc.CreateStation(bg, "admin-1", StationInput{Name: name, Village: name, District: district, State: "Uttar Pradesh"})
	if err != nil {
		t.Fatalf("CreateStation(%q) error = %v", name, err)
	}
	return st
}

func (f *fixture) device(t *testing.T, id string) devices.DeviceID {
	t.Helper()
	d := devices.DeviceID(id)
	if _, err := f.svc.RegisterDevice(bg, "admin-1", d, true); err != nil {
		t.Fatalf("RegisterDevice(%s) error = %v", id, err)
	}
	return d
}

func TestCreateStationDerivesTheCode(t *testing.T) {
	f := newFixture(t)

	st := f.station(t, "Reoti", "Ballia")
	if st.Code != "TANZILREOTI" || st.ID.IsZero() || !st.CreatedAt.Equal(testNow) || !st.ClosedAt.IsZero() {
		t.Fatalf("station = %+v", st)
	}
	got, err := f.repo.GetByCode(bg, "TANZILREOTI")
	if err != nil || got.ID != st.ID {
		t.Fatalf("the station must be stored: %+v, %v", got, err)
	}

	if long := f.station(t, "Sikandarpur Kalan", "Ballia"); long.Code != "TANZILSIKANDARPURKALAN" {
		t.Fatalf("code = %q; spaces must be dropped", long.Code)
	}
}

func TestCreateStationWithAnExplicitCode(t *testing.T) {
	f := newFixture(t)
	in := StationInput{Name: "रेवती", Village: "रेवती", District: "Ballia", State: "Uttar Pradesh"}

	if _, err := f.svc.CreateStation(bg, "admin-1", in); apperr.CodeOf(err) != "station_name_invalid" {
		t.Fatalf("a name in another script needs a code: %v", err)
	}

	in.Code = "TANZILREVATI"
	st, err := f.svc.CreateStation(bg, "admin-1", in)
	if err != nil || st.Code != "TANZILREVATI" || st.Name != "रेवती" {
		t.Fatalf("CreateStation() = %+v, %v", st, err)
	}

	for _, code := range []string{"REOTI123", "tanzilreoti", "TANZIL", "TANZIL-X", "TANZIL" + "ABCDEFGHIJKLMNOPQRSTUVWXYZ"} {
		bad := in
		bad.Code = code
		if _, err := f.svc.CreateStation(bg, "admin-1", bad); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("code %q: err = %v, want invalid", code, err)
		}
	}
}

func TestCreateStationRefusesDuplicates(t *testing.T) {
	f := newFixture(t)
	f.station(t, "Reoti", "Ballia")

	_, err := f.svc.CreateStation(bg, "admin-1", StationInput{Name: "Reoti", Village: "Reoti", District: "Mau", State: "Uttar Pradesh"})
	if apperr.CodeOf(err) != "station_code_taken" || apperr.KindOf(err) != apperr.KindConflict {
		t.Fatalf("the same code in another district: %v", err)
	}

	_, err = f.svc.CreateStation(bg, "admin-1", StationInput{Name: "Reoti", Village: "Reoti", District: "Ballia", State: "Uttar Pradesh", Code: "TANZILREOTI2"})
	if apperr.CodeOf(err) != "station_name_taken" {
		t.Fatalf("the same name in the same district: %v", err)
	}
}

func TestCreateStationValidation(t *testing.T) {
	f := newFixture(t)
	good := StationInput{Name: "Reoti", Village: "Reoti", District: "Ballia", State: "Uttar Pradesh"}

	tests := []struct {
		name  string
		actor string
		mod   func(in *StationInput)
		code  string
	}{
		{"no actor", "", func(*StationInput) {}, "actor_invalid"},
		{"empty name", "admin-1", func(in *StationInput) { in.Name = "" }, "station_name_invalid"},
		{"name of 25 characters", "admin-1", func(in *StationInput) { in.Name = "ABCDEFGHIJKLMNOPQRSTUVWXY" }, "station_name_invalid"},
		{"name with punctuation", "admin-1", func(in *StationInput) { in.Name = "Reoti-1" }, "station_name_invalid"},
		{"empty village", "admin-1", func(in *StationInput) { in.Village = "" }, "station_invalid"},
		{"empty district", "admin-1", func(in *StationInput) { in.District = "" }, "station_invalid"},
		{"name with surrounding space", "admin-1", func(in *StationInput) { in.Name = " Reoti" }, "station_invalid"},
	}
	for _, tt := range tests {
		in := good
		tt.mod(&in)
		if _, err := f.svc.CreateStation(bg, tt.actor, in); apperr.CodeOf(err) != tt.code {
			t.Errorf("%s: err = %v, want %s", tt.name, err, tt.code)
		}
	}
}

func TestCloseStation(t *testing.T) {
	f := newFixture(t)
	st := f.station(t, "Reoti", "Ballia")
	dev := f.device(t, "ESP32-S3-FLEET-0001")
	if _, err := f.svc.BindDevice(bg, "admin-1", st.ID, dev, time.Time{}); err != nil {
		t.Fatal(err)
	}

	f.clk.Advance(time.Hour)
	closed, err := f.svc.CloseStation(bg, "admin-1", st.ID)
	if err != nil || !closed.ClosedAt.Equal(testNow.Add(time.Hour)) {
		t.Fatalf("CloseStation() = %+v, %v", closed, err)
	}
	bindings, err := f.svc.Bindings(bg, st.ID)
	if err != nil || len(bindings) != 1 || !bindings[0].To.Equal(testNow.Add(time.Hour)) {
		t.Fatalf("closing a station must end its binding: %+v, %v", bindings, err)
	}

	if _, err := f.svc.CloseStation(bg, "admin-1", st.ID); apperr.CodeOf(err) != "station_already_closed" {
		t.Fatalf("closing twice: %v", err)
	}
	other, _ := stations.NewStationID(nil, nil)
	if _, err := f.svc.CloseStation(bg, "admin-1", other); apperr.CodeOf(err) != "station_not_found" {
		t.Fatalf("closing an unknown station: %v", err)
	}
	if _, err := f.svc.CloseStation(bg, "", st.ID); apperr.CodeOf(err) != "actor_invalid" {
		t.Fatalf("no actor: %v", err)
	}
}

func TestRegisterAndRevokeDevices(t *testing.T) {
	f := newFixture(t)
	dev := f.device(t, "ESP32-S3-FLEET-0001")

	if _, err := f.svc.RegisterDevice(bg, "admin-1", dev, true); apperr.CodeOf(err) != "device_exists" {
		t.Fatalf("registering twice: %v", err)
	}
	if _, err := f.svc.RegisterDevice(bg, "admin-1", "bad", true); apperr.CodeOf(err) != "device_id_invalid" {
		t.Fatalf("an invalid ID: %v", err)
	}
	if _, err := f.svc.RegisterDevice(bg, "", "ESP32-S3-FLEET-0002", true); apperr.CodeOf(err) != "actor_invalid" {
		t.Fatalf("no actor: %v", err)
	}

	f.clk.Advance(time.Hour)
	rev, err := f.svc.RevokeDevice(bg, "admin-1", dev)
	if err != nil || !rev.Revoked() || !rev.RevokedAt.Equal(testNow.Add(time.Hour)) {
		t.Fatalf("RevokeDevice() = %+v, %v", rev, err)
	}
	f.clk.Advance(time.Hour)
	if again, err := f.svc.RevokeDevice(bg, "admin-1", dev); err != nil || !again.RevokedAt.Equal(testNow.Add(time.Hour)) {
		t.Fatalf("revoking twice must keep the first time: %+v, %v", again, err)
	}
	if _, err := f.svc.RevokeDevice(bg, "admin-1", "ESP32-S3-FLEET-0099"); apperr.CodeOf(err) != "device_not_found" {
		t.Fatalf("revoking an unknown device: %v", err)
	}

	got, err := f.svc.GetDevice(bg, dev)
	if err != nil || !got.Revoked() {
		t.Fatalf("GetDevice() = %+v, %v", got, err)
	}
	list, err := f.svc.ListDevices(bg, "", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListDevices() = %+v, %v", list, err)
	}
}

func TestBindDevice(t *testing.T) {
	f := newFixture(t)
	st := f.station(t, "Reoti", "Ballia")
	dev := f.device(t, "ESP32-S3-FLEET-0001")

	if _, err := f.svc.BindDevice(bg, "admin-1", st.ID, "ESP32-S3-FLEET-0099", time.Time{}); apperr.CodeOf(err) != "device_not_registered" || apperr.KindOf(err) != apperr.KindNotFound {
		t.Fatalf("an unregistered device: %v", err)
	}
	if _, err := f.svc.BindDevice(bg, "admin-1", st.ID, "bad", time.Time{}); apperr.CodeOf(err) != "device_id_invalid" {
		t.Fatalf("an invalid device ID: %v", err)
	}
	if _, err := f.svc.BindDevice(bg, "admin-1", st.ID, dev, testNow.Add(time.Hour)); apperr.CodeOf(err) != "binding_in_future" {
		t.Fatalf("a binding an hour in the future: %v", err)
	}
	if _, err := f.svc.BindDevice(bg, "admin-1", st.ID, dev, st.CreatedAt.Add(-time.Hour)); apperr.CodeOf(err) != "binding_before_station" {
		t.Fatalf("a binding before the station existed: %v", err)
	}
	other, _ := stations.NewStationID(nil, nil)
	if _, err := f.svc.BindDevice(bg, "admin-1", other, dev, time.Time{}); apperr.CodeOf(err) != "station_not_found" {
		t.Fatalf("an unknown station: %v", err)
	}

	b, err := f.svc.BindDevice(bg, "admin-1", st.ID, dev, testNow.Add(4*time.Minute))
	if err != nil || b.StationID != st.ID || b.DeviceID != dev || !b.From.Equal(testNow.Add(4*time.Minute)) {
		t.Fatalf("BindDevice() with a small clock difference = %+v, %v", b, err)
	}
}

func TestBindDeviceDefaultsToNowAndRefusesConflicts(t *testing.T) {
	f := newFixture(t)
	st1, st2 := f.station(t, "Reoti", "Ballia"), f.station(t, "Sadar", "Ballia")
	d1, d2 := f.device(t, "ESP32-S3-FLEET-0001"), f.device(t, "ESP32-S3-FLEET-0002")

	b, err := f.svc.BindDevice(bg, "admin-1", st1.ID, d1, time.Time{})
	if err != nil || !b.From.Equal(testNow) {
		t.Fatalf("BindDevice() = %+v, %v; want a binding from now", b, err)
	}
	if _, err := f.svc.BindDevice(bg, "admin-1", st1.ID, d2, time.Time{}); apperr.CodeOf(err) != "binding_overlap_station" {
		t.Fatalf("a second device at the same station: %v", err)
	}
	if _, err := f.svc.BindDevice(bg, "admin-1", st2.ID, d1, time.Time{}); apperr.CodeOf(err) != "binding_overlap_device" {
		t.Fatalf("the same device at a second station: %v", err)
	}
	if _, err := f.svc.BindDevice(bg, "", st2.ID, d2, time.Time{}); apperr.CodeOf(err) != "actor_invalid" {
		t.Fatalf("no actor: %v", err)
	}
}

func TestBindingARevokedDeviceIsRefused(t *testing.T) {
	f := newFixture(t)
	st := f.station(t, "Reoti", "Ballia")
	dev := f.device(t, "ESP32-S3-FLEET-0001")
	if _, err := f.svc.RevokeDevice(bg, "admin-1", dev); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.BindDevice(bg, "admin-1", st.ID, dev, time.Time{}); apperr.CodeOf(err) != "device_revoked" || apperr.KindOf(err) != apperr.KindConflict {
		t.Fatalf("BindDevice() of a revoked device: %v", err)
	}
	if _, err := f.svc.ReplaceDevice(bg, "admin-1", st.ID, dev, time.Time{}); apperr.CodeOf(err) != "device_revoked" {
		t.Fatalf("ReplaceDevice() with a revoked device: %v", err)
	}
}

func TestBindingToAClosedStationIsRefused(t *testing.T) {
	f := newFixture(t)
	st := f.station(t, "Reoti", "Ballia")
	dev := f.device(t, "ESP32-S3-FLEET-0001")
	f.clk.Advance(time.Hour)
	if _, err := f.svc.CloseStation(bg, "admin-1", st.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := f.svc.BindDevice(bg, "admin-1", st.ID, dev, time.Time{}); apperr.CodeOf(err) != "station_closed" {
		t.Fatalf("BindDevice() at a closed station: %v", err)
	}
}

func TestReplaceDevice(t *testing.T) {
	f := newFixture(t)
	st := f.station(t, "Reoti", "Ballia")
	d1, d2 := f.device(t, "ESP32-S3-FLEET-0001"), f.device(t, "ESP32-S3-FLEET-0002")

	if _, err := f.svc.ReplaceDevice(bg, "admin-1", st.ID, d1, time.Time{}); apperr.CodeOf(err) != "binding_not_found" {
		t.Fatalf("replacing at a station without a device: %v", err)
	}
	if _, err := f.svc.BindDevice(bg, "admin-1", st.ID, d1, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ReplaceDevice(bg, "admin-1", st.ID, d2, time.Time{}); apperr.CodeOf(err) != "binding_close_time_invalid" {
		t.Fatalf("replacing at the very moment the first binding started: %v", err)
	}
	if _, err := f.svc.ReplaceDevice(bg, "admin-1", st.ID, "ESP32-S3-FLEET-0099", time.Time{}); apperr.CodeOf(err) != "device_not_registered" {
		t.Fatalf("replacing with an unregistered device: %v", err)
	}

	f.clk.Advance(time.Hour)
	if _, err := f.svc.ReplaceDevice(bg, "admin-1", st.ID, d1, time.Time{}); apperr.CodeOf(err) != "device_already_bound" {
		t.Fatalf("replacing a device with itself: %v", err)
	}
	b, err := f.svc.ReplaceDevice(bg, "admin-1", st.ID, d2, time.Time{})
	if err != nil || b.DeviceID != d2 || !b.From.Equal(testNow.Add(time.Hour)) {
		t.Fatalf("ReplaceDevice() = %+v, %v", b, err)
	}

	history, err := f.svc.Bindings(bg, st.ID)
	if err != nil || len(history) != 2 {
		t.Fatalf("Bindings() = %+v, %v", history, err)
	}
	if history[0].DeviceID != d1 || !history[0].To.Equal(testNow.Add(time.Hour)) || history[1].DeviceID != d2 || !history[1].To.IsZero() {
		t.Fatalf("history = %+v; the first binding must end when the second starts", history)
	}
}

func TestNewServiceValidation(t *testing.T) {
	if _, err := NewService(Deps{Devices: devices.NewMemoryRegistry()}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("no station repository: %v", err)
	}
	if _, err := NewService(Deps{Stations: stations.NewMemoryRepository()}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("no device registry: %v", err)
	}
}
