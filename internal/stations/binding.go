package stations

import (
	"fmt"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// Binding records that a device served a station during [From, To).
//
// To is the zero time while the binding is still open. Replacing a faulty
// board closes its binding and opens a new one for the replacement; the
// station and its history stay the same.
type Binding struct {
	StationID StationID
	DeviceID  devices.DeviceID
	From      time.Time
	To        time.Time
}

// Validate reports whether the binding is well formed.
func (b Binding) Validate() error {
	if b.StationID.IsZero() {
		return apperr.New(apperr.KindInvalid, "binding_invalid", "binding has no station")
	}
	if err := b.DeviceID.Validate(); err != nil {
		return err
	}
	if b.From.IsZero() {
		return apperr.New(apperr.KindInvalid, "binding_invalid", "binding has no start time")
	}
	if !b.To.IsZero() && !b.To.After(b.From) {
		return apperr.New(apperr.KindInvalid, "binding_invalid", "binding must end after it starts")
	}
	return nil
}

// ActiveAt reports whether the binding covers instant t. The start is
// inclusive and the end is exclusive.
func (b Binding) ActiveAt(t time.Time) bool {
	if t.Before(b.From) {
		return false
	}
	return b.To.IsZero() || t.Before(b.To)
}

// ValidateBindings checks every binding and the two uniqueness rules: at any
// moment a station has at most one device, and a device serves at most one
// station. It compares every pair, so use it on the histories of one station
// or one device, not on a whole fleet.
func ValidateBindings(bindings []Binding) error {
	for i, b := range bindings {
		if err := b.Validate(); err != nil {
			return apperr.Wrap(apperr.KindInvalid, "binding_invalid",
				fmt.Sprintf("binding %d is invalid", i), err)
		}
	}
	for i := 0; i < len(bindings); i++ {
		for j := i + 1; j < len(bindings); j++ {
			a, b := bindings[i], bindings[j]
			if !overlaps(a, b) {
				continue
			}
			if a.StationID == b.StationID {
				return apperr.New(apperr.KindConflict, "binding_overlap_station",
					"a station cannot have two devices at the same time")
			}
			if a.DeviceID == b.DeviceID {
				return apperr.New(apperr.KindConflict, "binding_overlap_device",
					"a device cannot serve two stations at the same time")
			}
		}
	}
	return nil
}

func overlaps(a, b Binding) bool {
	return beforeEnd(a.From, b) && beforeEnd(b.From, a)
}

func beforeEnd(t time.Time, b Binding) bool {
	return b.To.IsZero() || t.Before(b.To)
}
