// Package telemetry holds the telemetry domain types.
package telemetry

import (
	"fmt"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// RecordKey uniquely identifies one measurement record from one device:
// the device, the boot counter and the per-boot sequence number.
//
// The boot counter makes the pair (Boot, Seq) strictly increasing for a
// device even when the sequence restarts after a reboot. It is the
// idempotency key for duplicate delivery and the basis for gap and
// out-of-order detection. Whether Boot and Seq start at 0 or 1 is defined by
// the firmware contract; this type does not assume either.
type RecordKey struct {
	Device devices.DeviceID
	Boot   uint32
	Seq    uint64
}

// Validate reports whether the key refers to a valid device.
func (k RecordKey) Validate() error {
	return k.Device.Validate()
}

// String returns "device/boot/seq", suitable as a deduplication key.
func (k RecordKey) String() string {
	return fmt.Sprintf("%s/%d/%d", k.Device, k.Boot, k.Seq)
}

// Compare orders two keys of the same device: -1 if k is older than o, 0 if
// they are the same record and 1 if k is newer. Keys of different devices
// cannot be ordered and return an error.
func (k RecordKey) Compare(o RecordKey) (int, error) {
	if k.Device != o.Device {
		return 0, apperr.New(apperr.KindInvalid, "record_key_device_mismatch",
			"record keys belong to different devices")
	}
	switch {
	case k.Boot < o.Boot:
		return -1, nil
	case k.Boot > o.Boot:
		return 1, nil
	case k.Seq < o.Seq:
		return -1, nil
	case k.Seq > o.Seq:
		return 1, nil
	}
	return 0, nil
}

// MissingBetween returns how many records are missing between prev and next
// when both belong to the same device and the same boot and next is newer.
// ok is false when no count can be given: different device, different boot
// (the number of records lost across a reboot is unknowable), or next is not
// newer than prev.
func MissingBetween(prev, next RecordKey) (missing uint64, ok bool) {
	if prev.Device != next.Device || prev.Boot != next.Boot || next.Seq <= prev.Seq {
		return 0, false
	}
	return next.Seq - prev.Seq - 1, true
}
