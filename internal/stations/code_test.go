package stations

import (
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestDeriveStationCode(t *testing.T) {
	tests := []struct {
		name string
		want StationCode
	}{
		{"Reoti", "TANZILREOTI"},
		{"reoti", "TANZILREOTI"},
		{"  Reoti  ", "TANZILREOTI"},
		{"Raja Ka Gaon", "TANZILRAJAKAGAON"},
		{"Block 7", "TANZILBLOCK7"},
		{strings.Repeat("A", 24), StationCode("TANZIL" + strings.Repeat("A", 24))},
	}
	for _, tt := range tests {
		got, err := DeriveStationCode(tt.name)
		if err != nil || got != tt.want {
			t.Errorf("DeriveStationCode(%q) = %q, %v; want %q", tt.name, got, err, tt.want)
		}
	}
}

func TestDeriveStationCodeRejectsBadNames(t *testing.T) {
	bad := []string{"", "   ", "Reoti-Gaon", "Name_1", "रेओटी", strings.Repeat("A", 25), "Reoti\n"}
	for _, name := range bad {
		_, err := DeriveStationCode(name)
		if apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("DeriveStationCode(%q) error = %v, want invalid", name, err)
		}
	}
}

func TestParseStationCode(t *testing.T) {
	tests := []struct {
		in string
		ok bool
	}{
		{"TANZILREOTI", true},
		{"ABC1", true},
		{strings.Repeat("A", 32), true},
		{"tanzilreoti", false},
		{"TANZIL REOTI", false},
		{"TANZIL-REOTI", false},
		{"ABC", false},
		{strings.Repeat("A", 33), false},
		{"", false},
	}
	for _, tt := range tests {
		_, err := ParseStationCode(tt.in)
		if (err == nil) != tt.ok {
			t.Errorf("ParseStationCode(%q) error = %v, want ok=%v", tt.in, err, tt.ok)
		}
		if err != nil && apperr.CodeOf(err) != "station_code_invalid" {
			t.Errorf("ParseStationCode(%q) code = %q", tt.in, apperr.CodeOf(err))
		}
	}
}
