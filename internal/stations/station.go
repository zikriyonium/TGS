package stations

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const maxStationNameRunes = 24

const maxPlaceNameRunes = 100

// Station is a logical observation point. Its code and ID never change; the
// device installed at it can (see Binding). A station that is relocated is
// closed and a new station is created (original document, section 11).
//
// Geographic coordinates are added together with the geography domain.
type Station struct {
	ID        StationID
	Code      StationCode
	Name      string
	Village   string
	District  string
	State     string
	CreatedAt time.Time
	ClosedAt  time.Time
}

// Validate reports whether the station is well formed. ClosedAt is the zero
// time while the station is open.
func (s Station) Validate() error {
	if s.ID.IsZero() {
		return invalidStation("station has no ID")
	}
	if _, err := ParseStationCode(string(s.Code)); err != nil {
		return err
	}
	if err := checkText("name", s.Name, maxStationNameRunes); err != nil {
		return err
	}
	if err := checkText("village", s.Village, maxPlaceNameRunes); err != nil {
		return err
	}
	if err := checkText("district", s.District, maxPlaceNameRunes); err != nil {
		return err
	}
	if err := checkText("state", s.State, maxPlaceNameRunes); err != nil {
		return err
	}
	if s.CreatedAt.IsZero() {
		return invalidStation("station has no creation time")
	}
	if !s.ClosedAt.IsZero() && !s.ClosedAt.After(s.CreatedAt) {
		return invalidStation("station must be closed after it was created")
	}
	return nil
}

func checkText(field, value string, maxRunes int) error {
	bad := !utf8.ValidString(value) ||
		strings.TrimSpace(value) == "" ||
		strings.TrimSpace(value) != value ||
		utf8.RuneCountInString(value) > maxRunes
	if !bad {
		for _, r := range value {
			if unicode.IsControl(r) {
				bad = true
				break
			}
		}
	}
	if bad {
		return invalidStation(fmt.Sprintf(
			"%s must be 1-%d characters without control characters or surrounding spaces", field, maxRunes))
	}
	return nil
}

func invalidStation(msg string) error {
	return apperr.New(apperr.KindInvalid, "station_invalid", msg)
}
