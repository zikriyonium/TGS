package telemetry

import (
	"testing"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const devX devices.DeviceID = "ESP32-S3-202611-15-XXXXXXXXXXXX"

const devY devices.DeviceID = "ESP32-S3-202611-15-YYYYYYYYYYYY"

func key(dev devices.DeviceID, boot uint32, seq uint64) RecordKey {
	return RecordKey{Device: dev, Boot: boot, Seq: seq}
}

func TestCompare(t *testing.T) {
	tests := []struct {
		name string
		a, b RecordKey
		want int
	}{
		{"same record", key(devX, 1, 10), key(devX, 1, 10), 0},
		{"older sequence", key(devX, 1, 9), key(devX, 1, 10), -1},
		{"newer sequence", key(devX, 1, 11), key(devX, 1, 10), 1},
		{"newer boot beats higher sequence", key(devX, 2, 1), key(devX, 1, 999), 1},
		{"older boot loses to lower sequence", key(devX, 1, 999), key(devX, 2, 1), -1},
	}
	for _, tt := range tests {
		got, err := tt.a.Compare(tt.b)
		if err != nil || got != tt.want {
			t.Errorf("%s: Compare() = %d, %v; want %d", tt.name, got, err, tt.want)
		}
	}
}

func TestCompareDifferentDevices(t *testing.T) {
	_, err := key(devX, 1, 1).Compare(key(devY, 1, 1))
	if apperr.CodeOf(err) != "record_key_device_mismatch" {
		t.Fatalf("err = %v, want record_key_device_mismatch", err)
	}
}

func TestMissingBetween(t *testing.T) {
	tests := []struct {
		name        string
		prev, next  RecordKey
		wantMissing uint64
		wantOK      bool
	}{
		{"consecutive", key(devX, 1, 5), key(devX, 1, 6), 0, true},
		{"gap of three", key(devX, 1, 5), key(devX, 1, 9), 3, true},
		{"duplicate", key(devX, 1, 5), key(devX, 1, 5), 0, false},
		{"out of order", key(devX, 1, 9), key(devX, 1, 5), 0, false},
		{"reboot", key(devX, 1, 50), key(devX, 2, 1), 0, false},
		{"different device", key(devX, 1, 1), key(devY, 1, 2), 0, false},
	}
	for _, tt := range tests {
		got, ok := MissingBetween(tt.prev, tt.next)
		if got != tt.wantMissing || ok != tt.wantOK {
			t.Errorf("%s: MissingBetween() = %d, %v; want %d, %v", tt.name, got, ok, tt.wantMissing, tt.wantOK)
		}
	}
}

func TestKeyStringAndValidate(t *testing.T) {
	k := key(devX, 3, 42)
	if got := k.String(); got != "ESP32-S3-202611-15-XXXXXXXXXXXX/3/42" {
		t.Fatalf("String() = %q", got)
	}
	if err := k.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	if err := key(devices.DeviceID("bad"), 1, 1).Validate(); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("invalid device: Validate() = %v", err)
	}
}
