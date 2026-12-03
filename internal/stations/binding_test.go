package stations

import (
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

const devA devices.DeviceID = "ESP32-S3-202611-15-AAAAAAAAAAAA"

const devB devices.DeviceID = "ESP32-S3-202611-15-BBBBBBBBBBBB"

var bindBase = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func at(days int) time.Time { return bindBase.AddDate(0, 0, days) }

func bind(station StationID, dev devices.DeviceID, from, to time.Time) Binding {
	return Binding{StationID: station, DeviceID: dev, From: from, To: to}
}

func TestBindingValidate(t *testing.T) {
	s := newTestID(t, clock.NewFake(idTestTime), 1)

	if err := bind(s, devA, at(0), time.Time{}).Validate(); err != nil {
		t.Fatalf("open binding should be valid: %v", err)
	}
	if err := bind(s, devA, at(0), at(5)).Validate(); err != nil {
		t.Fatalf("closed binding should be valid: %v", err)
	}

	bad := map[string]Binding{
		"zero station":       bind(StationID{}, devA, at(0), time.Time{}),
		"invalid device":     bind(s, devices.DeviceID("x"), at(0), time.Time{}),
		"zero start":         bind(s, devA, time.Time{}, time.Time{}),
		"end before start":   bind(s, devA, at(5), at(1)),
		"empty time range":   bind(s, devA, at(5), at(5)),
	}
	for name, b := range bad {
		if err := b.Validate(); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: Validate() = %v, want invalid", name, err)
		}
	}
}

func TestBindingActiveAt(t *testing.T) {
	s := newTestID(t, clock.NewFake(idTestTime), 1)
	closed := bind(s, devA, at(1), at(3))

	checks := []struct {
		when time.Time
		want bool
	}{
		{at(0), false},
		{at(1), true},
		{at(2), true},
		{at(3), false},
		{at(4), false},
	}
	for _, c := range checks {
		if got := closed.ActiveAt(c.when); got != c.want {
			t.Errorf("closed.ActiveAt(%v) = %v, want %v", c.when, got, c.want)
		}
	}

	open := bind(s, devA, at(1), time.Time{})
	if open.ActiveAt(at(0)) || !open.ActiveAt(at(1)) || !open.ActiveAt(at(1000)) {
		t.Error("open-ended binding has wrong activity window")
	}
}

func TestValidateBindingsAllowsReplacement(t *testing.T) {
	s := newTestID(t, clock.NewFake(idTestTime), 1)
	history := []Binding{
		bind(s, devA, at(0), at(10)),
		bind(s, devB, at(10), time.Time{}),
	}
	if err := ValidateBindings(history); err != nil {
		t.Fatalf("board replacement should be valid: %v", err)
	}
}

func TestValidateBindingsRejectsOverlaps(t *testing.T) {
	clk := clock.NewFake(idTestTime)
	s1 := newTestID(t, clk, 1)
	s2 := newTestID(t, clk, 2)

	twoDevicesOneStation := []Binding{
		bind(s1, devA, at(0), at(10)),
		bind(s1, devB, at(5), time.Time{}),
	}
	if err := ValidateBindings(twoDevicesOneStation); apperr.CodeOf(err) != "binding_overlap_station" {
		t.Errorf("same station overlap: err = %v", err)
	}

	oneDeviceTwoStations := []Binding{
		bind(s1, devA, at(0), time.Time{}),
		bind(s2, devA, at(5), at(8)),
	}
	if err := ValidateBindings(oneDeviceTwoStations); apperr.CodeOf(err) != "binding_overlap_device" {
		t.Errorf("same device overlap: err = %v", err)
	}
}

func TestValidateBindingsReportsInvalidEntry(t *testing.T) {
	err := ValidateBindings([]Binding{{}})
	if apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("err = %v, want invalid", err)
	}
}
