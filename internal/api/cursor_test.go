package api

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestCursorRoundTrip(t *testing.T) {
	c := encodeCursor("stations", "TANZILREOTI")
	got, err := decodeCursor("stations", c)
	if err != nil || got != "TANZILREOTI" {
		t.Fatalf("decodeCursor() = %q, %v", got, err)
	}
}

func TestCursorRejectsBadInput(t *testing.T) {
	valid := encodeCursor("stations", "X")
	tooLongValue := encodeCursor("stations", strings.Repeat("a", 257))
	empty := base64.RawURLEncoding.EncodeToString([]byte(`{"k":"stations","v":""}`))
	extra := base64.RawURLEncoding.EncodeToString([]byte(`not json`))

	tests := []struct {
		name   string
		kind   string
		cursor string
	}{
		{"empty", "stations", ""},
		{"not base64", "stations", "!!!"},
		{"not JSON", "stations", extra},
		{"wrong kind", "history", valid},
		{"empty value", "stations", empty},
		{"value too long", "stations", tooLongValue},
		{"cursor too long", "stations", strings.Repeat("a", 600)},
	}
	for _, tt := range tests {
		if _, err := decodeCursor(tt.kind, tt.cursor); apperr.CodeOf(err) != "cursor_invalid" || apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid/cursor_invalid", tt.name, err)
		}
	}
}
