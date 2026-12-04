package stations

import (
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

func testStation(t *testing.T, seed byte, code, name string) Station {
	t.Helper()
	return Station{
		ID:        newTestID(t, clock.NewFake(idTestTime), seed),
		Code:      StationCode(code),
		Name:      name,
		Village:   name,
		District:  "Ballia",
		State:     "Uttar Pradesh",
		CreatedAt: at(0),
	}
}

func TestStationValidateAcceptsValidStations(t *testing.T) {
	valid := []Station{
		testStation(t, 1, "TANZILREOTI", "Reoti"),
		testStation(t, 2, "TANZILHINDI", "रेओटी"),
		testStation(t, 3, "TANZILLONGEST", strings.Repeat("a", 24)),
	}
	closed := testStation(t, 4, "TANZILCLOSED", "Closed")
	closed.ClosedAt = at(3)
	valid = append(valid, closed)

	for _, s := range valid {
		if err := s.Validate(); err != nil {
			t.Errorf("Validate(%q) = %v, want nil", s.Code, err)
		}
	}
}

func TestStationValidateRejectsInvalidStations(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(s *Station)
	}{
		{"zero id", func(s *Station) { s.ID = StationID{} }},
		{"bad code", func(s *Station) { s.Code = "bad" }},
		{"empty name", func(s *Station) { s.Name = "" }},
		{"name too long", func(s *Station) { s.Name = strings.Repeat("a", 25) }},
		{"name with surrounding space", func(s *Station) { s.Name = " Reoti" }},
		{"name with control character", func(s *Station) { s.Name = "Re\x00oti" }},
		{"invalid utf-8", func(s *Station) { s.Name = "Re\xffoti" }},
		{"empty village", func(s *Station) { s.Village = "" }},
		{"empty district", func(s *Station) { s.District = "" }},
		{"empty state", func(s *Station) { s.State = "  " }},
		{"zero creation time", func(s *Station) { s.CreatedAt = s.CreatedAt.AddDate(-100, 0, 0).Truncate(0); s.CreatedAt = s.CreatedAt.UTC(); s.CreatedAt = s.CreatedAt.Add(-s.CreatedAt.Sub(s.CreatedAt)); s.CreatedAt = s.ClosedAt }},
		{"closed before created", func(s *Station) { s.ClosedAt = at(-1) }},
		{"closed at creation time", func(s *Station) { s.ClosedAt = s.CreatedAt }},
	}
	for _, tt := range tests {
		s := testStation(t, 1, "TANZILREOTI", "Reoti")
		tt.mutate(&s)
		if err := s.Validate(); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: Validate() = %v, want invalid", tt.name, err)
		}
	}
}
