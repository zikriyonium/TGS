package stations

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

type constReader byte

func (c constReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(c)
	}
	return len(p), nil
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("entropy source failed") }

var idTestTime = time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)

func newTestID(t *testing.T, clk clock.Clock, seed byte) StationID {
	t.Helper()
	id, err := NewStationID(clk, constReader(seed))
	if err != nil {
		t.Fatalf("NewStationID() error = %v", err)
	}
	return id
}

func TestNewStationIDLayout(t *testing.T) {
	id := newTestID(t, clock.NewFake(idTestTime), 0xAB)

	if id[6]>>4 != 7 {
		t.Fatalf("version nibble = %d, want 7", id[6]>>4)
	}
	if id[8]>>6 != 2 {
		t.Fatalf("variant bits = %b, want 10", id[8]>>6)
	}

	var ms uint64
	for _, b := range id[0:6] {
		ms = ms<<8 | uint64(b)
	}
	if ms != uint64(idTestTime.UnixMilli()) {
		t.Fatalf("embedded timestamp = %d, want %d", ms, idTestTime.UnixMilli())
	}
	if id.IsZero() {
		t.Fatal("generated ID must not be zero")
	}
}

func TestStationIDsSortByCreationTime(t *testing.T) {
	clk := clock.NewFake(idTestTime)
	first := newTestID(t, clk, 0x11)
	clk.Advance(time.Millisecond)
	second := newTestID(t, clk, 0x11)
	clk.Advance(time.Second)
	third := newTestID(t, clk, 0x11)

	if !(first.String() < second.String() && second.String() < third.String()) {
		t.Fatalf("IDs are not time-ordered: %s %s %s", first, second, third)
	}
}

func TestStationIDRoundTrip(t *testing.T) {
	id := newTestID(t, clock.NewFake(idTestTime), 0x5C)
	text := id.String()
	if len(text) != 36 {
		t.Fatalf("String() length = %d", len(text))
	}
	back, err := ParseStationID(text)
	if err != nil || back != id {
		t.Fatalf("ParseStationID(%q) = %v, %v; want %v", text, back, err, id)
	}
}

func TestParseStationIDRejectsBadInput(t *testing.T) {
	bad := []string{
		"",
		"not-a-uuid",
		"550e8400-e29b-41d4-a716-446655440000",
		"00000000-0000-0000-0000-000000000000",
		"018f0000-0000-7000-c000-000000000000",
		"018f0000-0000-7000-8000-00000000000g",
		"018f000000007000800000000000000000",
		"018f0000_0000_7000_8000_000000000000",
	}
	for _, s := range bad {
		_, err := ParseStationID(s)
		if apperr.CodeOf(err) != "station_id_invalid" {
			t.Errorf("ParseStationID(%q) error = %v, want station_id_invalid", s, err)
		}
	}
}

func TestNewStationIDFailures(t *testing.T) {
	if _, err := NewStationID(clock.NewFake(idTestTime), errReader{}); apperr.KindOf(err) != apperr.KindInternal {
		t.Errorf("failing entropy: err = %v, want internal", err)
	}
	if _, err := NewStationID(clock.NewFake(idTestTime), bytes.NewReader([]byte{1, 2})); err == nil {
		t.Error("short entropy should fail")
	}
	before := time.Date(1969, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := NewStationID(clock.NewFake(before), constReader(1)); apperr.KindOf(err) != apperr.KindInvalid {
		t.Errorf("pre-epoch clock: err = %v, want invalid", err)
	}
}

func TestNewStationIDDefaults(t *testing.T) {
	id, err := NewStationID(nil, nil)
	if err != nil || id.IsZero() {
		t.Fatalf("NewStationID(nil, nil) = %v, %v", id, err)
	}
	if _, err := ParseStationID(id.String()); err != nil {
		t.Fatalf("generated ID does not parse: %v", err)
	}
}
