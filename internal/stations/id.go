package stations

import (
	"crypto/rand"
	"encoding/hex"
	"io"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
)

// StationID is the internal, immutable station primary key: a UUID version 7
// (48-bit millisecond timestamp followed by random bits), so new IDs sort in
// creation order, which keeps database indexes compact.
type StationID [16]byte

// NewStationID creates a StationID. A nil clk uses the system clock and a nil
// entropy source uses crypto/rand.
func NewStationID(clk clock.Clock, entropy io.Reader) (StationID, error) {
	if clk == nil {
		clk = clock.System{}
	}
	if entropy == nil {
		entropy = rand.Reader
	}

	var id StationID
	if _, err := io.ReadFull(entropy, id[:]); err != nil {
		return StationID{}, apperr.Wrap(apperr.KindInternal, "uuid_entropy_failed",
			"could not read random bytes for station ID", err)
	}

	ms := clk.Now().UnixMilli()
	if ms < 0 || ms >= 1<<48 {
		return StationID{}, apperr.New(apperr.KindInvalid, "uuid_time_out_of_range",
			"clock is outside the range supported by UUID version 7")
	}
	id[0] = byte(ms >> 40)
	id[1] = byte(ms >> 32)
	id[2] = byte(ms >> 24)
	id[3] = byte(ms >> 16)
	id[4] = byte(ms >> 8)
	id[5] = byte(ms)
	id[6] = (id[6] & 0x0f) | 0x70
	id[8] = (id[8] & 0x3f) | 0x80
	return id, nil
}

// ParseStationID parses the canonical 8-4-4-4-12 text form. Only version 7
// UUIDs with the RFC 4122 variant are accepted.
func ParseStationID(s string) (StationID, error) {
	var id StationID
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return StationID{}, errIDInvalid()
	}
	raw, err := hex.DecodeString(s[0:8] + s[9:13] + s[14:18] + s[19:23] + s[24:])
	if err != nil || len(raw) != 16 {
		return StationID{}, errIDInvalid()
	}
	copy(id[:], raw)
	if id[6]>>4 != 7 || id[8]>>6 != 2 {
		return StationID{}, errIDInvalid()
	}
	return id, nil
}

// String returns the canonical lowercase 8-4-4-4-12 form.
func (id StationID) String() string {
	var buf [36]byte
	hex.Encode(buf[0:8], id[0:4])
	buf[8] = '-'
	hex.Encode(buf[9:13], id[4:6])
	buf[13] = '-'
	hex.Encode(buf[14:18], id[6:8])
	buf[18] = '-'
	hex.Encode(buf[19:23], id[8:10])
	buf[23] = '-'
	hex.Encode(buf[24:], id[10:])
	return string(buf[:])
}

// IsZero reports whether id is the zero value (not a valid ID).
func (id StationID) IsZero() bool { return id == StationID{} }

func errIDInvalid() error {
	return apperr.New(apperr.KindInvalid, "station_id_invalid",
		"station ID must be a version 7 UUID in canonical text form")
}
