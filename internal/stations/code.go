// Package stations holds the station identity types of TANZIL GEO SENTINEL.
//
// A station is the logical, long-lived observation point. A device is the
// physical board currently installed at it. They are linked by Binding
// records so that replacing a faulty board does not split the station's
// history.
package stations

import (
	"strings"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const codePrefix = "TANZIL"

const maxNameLen = 24

const minCodeLen = 4

const maxCodeLen = 32

// StationCode is the human-readable, fleet-unique, immutable station
// identifier from the original architecture document (section 11), for
// example TANZILREOTI.
//
// Rules: uppercase A-Z and 0-9 only, 4-32 characters. The exact length limits
// are PROPOSED; the document only requires uppercase, no spaces, derived from
// the name, unique and immutable. Uniqueness is enforced at enrolment by the
// store, not here.
type StationCode string

// ParseStationCode validates s and returns it as a StationCode.
func ParseStationCode(s string) (StationCode, error) {
	if len(s) < minCodeLen || len(s) > maxCodeLen {
		return "", errCodeInvalid()
	}
	for i := 0; i < len(s); i++ {
		if !isUpperAlnum(s[i]) {
			return "", errCodeInvalid()
		}
	}
	return StationCode(s), nil
}

// DeriveStationCode builds a code from a station name: "TANZIL" followed by
// the name in uppercase without spaces. The name may contain ASCII letters,
// digits and spaces only and must be at most 24 characters (document rule).
// Village names in other scripts must be transliterated first.
func DeriveStationCode(name string) (StationCode, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || len(trimmed) > maxNameLen {
		return "", errNameInvalid()
	}

	var b strings.Builder
	b.WriteString(codePrefix)
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		switch {
		case c == ' ':
			continue
		case c >= 'a' && c <= 'z':
			b.WriteByte(c - 'a' + 'A')
		case isUpperAlnum(c):
			b.WriteByte(c)
		default:
			return "", errNameInvalid()
		}
	}
	return ParseStationCode(b.String())
}

// String returns the code as text.
func (c StationCode) String() string { return string(c) }

func isUpperAlnum(c byte) bool {
	switch {
	case c >= 'A' && c <= 'Z':
		return true
	case c >= '0' && c <= '9':
		return true
	}
	return false
}

func errCodeInvalid() error {
	return apperr.New(apperr.KindInvalid, "station_code_invalid",
		"station code must be 4-32 characters of A-Z and 0-9")
}

func errNameInvalid() error {
	return apperr.New(apperr.KindInvalid, "station_name_invalid",
		"station name must be 1-24 ASCII letters, digits or spaces")
}
