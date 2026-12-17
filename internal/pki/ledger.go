package pki

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const entryIssued = "issued"

const entryRevoked = "revoked"

// Entry is one line of the ledger: a certificate that was issued, or one that
// was revoked.
type Entry struct {
	Type      string    `json:"type"`
	Serial    string    `json:"serial"`
	Kind      string    `json:"kind,omitempty"`
	Name      string    `json:"name,omitempty"`
	NotBefore time.Time `json:"not_before"`
	NotAfter  time.Time `json:"not_after"`
	Reason    int       `json:"reason"`
	At        time.Time `json:"at"`
}

// Ledger is the record of every certificate a CA has issued and revoked. The
// CRL is made from it.
type Ledger struct {
	entries []Entry
}

// NewLedger creates an empty Ledger.
func NewLedger() *Ledger { return &Ledger{} }

// RecordIssued adds a certificate that was issued.
func (l *Ledger) RecordIssued(i Issued, at time.Time) {
	l.entries = append(l.entries, Entry{
		Type: entryIssued, Serial: i.Serial, Kind: string(i.Kind), Name: i.Name,
		NotBefore: i.Cert.NotBefore.UTC(), NotAfter: i.Cert.NotAfter.UTC(), At: at.UTC(),
	})
}

func (l *Ledger) issued(serial string) (Entry, bool) {
	for _, e := range l.entries {
		if e.Type == entryIssued && e.Serial == serial {
			return e, true
		}
	}
	return Entry{}, false
}

func (l *Ledger) revoked(serial string) bool {
	for _, e := range l.entries {
		if e.Type == entryRevoked && e.Serial == serial {
			return true
		}
	}
	return false
}

// Revoke revokes the certificate with the given serial number. It refuses a
// serial number that was never issued and one that is revoked already.
func (l *Ledger) Revoke(serial string, reason int, at time.Time) error {
	n, err := ParseSerial(serial)
	if err != nil {
		return err
	}
	serial = SerialHex(n)
	if !ValidReason(reason) {
		return invalidf("pki_reason_invalid", "the reason must be 0 (unspecified), 1 (key compromise), 3 (affiliation changed), 4 (superseded) or 5 (cessation of operation)")
	}
	if _, ok := l.issued(serial); !ok {
		return apperr.New(apperr.KindNotFound, "pki_serial_unknown", "no certificate with this serial number was issued")
	}
	if l.revoked(serial) {
		return apperr.New(apperr.KindConflict, "pki_already_revoked", "this certificate is revoked already")
	}
	l.entries = append(l.entries, Entry{Type: entryRevoked, Serial: serial, Reason: reason, At: at.UTC()})
	return nil
}

// RevokeName revokes every certificate of the name (a device ID or a service
// name) that is not revoked yet, and returns how many there were.
func (l *Ledger) RevokeName(name string, reason int, at time.Time) (int, error) {
	if !ValidReason(reason) {
		return 0, invalidf("pki_reason_invalid", "the reason must be 0, 1, 3, 4 or 5")
	}
	var serials []string
	for _, e := range l.entries {
		if e.Type == entryIssued && e.Name == name && !l.revoked(e.Serial) {
			serials = append(serials, e.Serial)
		}
	}
	if len(serials) == 0 {
		return 0, apperr.New(apperr.KindNotFound, "pki_name_unknown", "no certificate that is not revoked belongs to this name")
	}
	for _, s := range serials {
		l.entries = append(l.entries, Entry{Type: entryRevoked, Serial: s, Reason: reason, At: at.UTC()})
	}
	return len(serials), nil
}

// RevocationsAt returns the revocations to put in a CRL at time now, ordered
// by serial number. A certificate that expired more than a day ago is left
// out: it cannot be used anyway.
func (l *Ledger) RevocationsAt(now time.Time) []Revocation {
	var out []Revocation
	for _, e := range l.entries {
		if e.Type != entryRevoked {
			continue
		}
		if issued, ok := l.issued(e.Serial); ok && issued.NotAfter.Before(now.Add(-24*time.Hour)) {
			continue
		}
		n, err := ParseSerial(e.Serial)
		if err != nil {
			continue
		}
		out = append(out, Revocation{Serial: n, At: e.At, Reason: e.Reason})
	}
	slices.SortFunc(out, func(a, b Revocation) int { return a.Serial.Cmp(b.Serial) })
	return out
}

// Entries returns a copy of the entries.
func (l *Ledger) Entries() []Entry { return slices.Clone(l.entries) }

// Issued returns the issued-entries of a name, oldest first.
func (l *Ledger) Issued(name string) []Entry {
	var out []Entry
	for _, e := range l.entries {
		if e.Type == entryIssued && e.Name == name {
			out = append(out, e)
		}
	}
	return out
}

// IsRevoked reports whether the certificate with the serial number is revoked.
func (l *Ledger) IsRevoked(serial string) bool {
	n, err := ParseSerial(serial)
	return err == nil && l.revoked(SerialHex(n))
}

// Write writes the ledger as JSON lines.
func (l *Ledger) Write(w io.Writer) error {
	for _, e := range l.entries {
		raw, err := json.Marshal(e)
		if err != nil {
			return apperr.Wrap(apperr.KindInternal, "pki_ledger_failed", "could not write the ledger", err)
		}
		if _, err := w.Write(append(raw, '\n')); err != nil {
			return apperr.Wrap(apperr.KindInternal, "pki_ledger_failed", "could not write the ledger", err)
		}
	}
	return nil
}

// ReadLedger reads a ledger written by Write. A line that is not valid makes
// the whole ledger invalid, so a damaged file is never used half-way.
func ReadLedger(r io.Reader) (*Ledger, error) {
	l := NewLedger()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for line := 1; sc.Scan(); line++ {
		text := strings.TrimSpace(sc.Text())
		if text == "" {
			continue
		}
		var e Entry
		dec := json.NewDecoder(bytes.NewReader([]byte(text)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil {
			return nil, invalidf("pki_ledger_invalid", "a line of the ledger is not valid")
		}
		if _, err := ParseSerial(e.Serial); err != nil || (e.Type != entryIssued && e.Type != entryRevoked) {
			return nil, invalidf("pki_ledger_invalid", "a line of the ledger is not valid")
		}
		l.entries = append(l.entries, e)
	}
	if err := sc.Err(); err != nil {
		return nil, invalidf("pki_ledger_invalid", "the ledger cannot be read")
	}
	return l, nil
}
