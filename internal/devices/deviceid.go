// Package devices holds the hardware-identity types of TANZIL GEO SENTINEL.
package devices

import (
	"strings"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const minDeviceIDLen = 8

const maxDeviceIDLen = 64

// DeviceID identifies a physical board (for example the Arc ID
// ESP32-S3-202611-15-<serial>). It is an opaque string: the backend never
// interprets the chip family, date or serial parts, so firmware can change
// its ID layout without a backend change.
//
// A DeviceID is public and is NOT a credential. Authentication is a separate
// concern (see the device authentication ADR).
//
// Rules (PROPOSED): 8-64 characters from A-Z, 0-9 and '-', not starting or
// ending with '-', and without "--".
type DeviceID string

// ParseDeviceID validates s and returns it as a DeviceID.
func ParseDeviceID(s string) (DeviceID, error) {
	id := DeviceID(s)
	if err := id.Validate(); err != nil {
		return "", err
	}
	return id, nil
}

// Validate reports whether the ID follows the rules above.
func (d DeviceID) Validate() error {
	s := string(d)
	if len(s) < minDeviceIDLen || len(s) > maxDeviceIDLen {
		return errDeviceIDInvalid()
	}
	if s[0] == '-' || s[len(s)-1] == '-' || strings.Contains(s, "--") {
		return errDeviceIDInvalid()
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '-' && !isUpperAlnum(c) {
			return errDeviceIDInvalid()
		}
	}
	return nil
}

// String returns the ID as text.
func (d DeviceID) String() string { return string(d) }

func isUpperAlnum(c byte) bool {
	switch {
	case c >= 'A' && c <= 'Z':
		return true
	case c >= '0' && c <= '9':
		return true
	}
	return false
}

func errDeviceIDInvalid() error {
	return apperr.New(apperr.KindInvalid, "device_id_invalid",
		"device ID must be 8-64 characters of A-Z, 0-9 and '-', and must not start or end with '-'")
}
