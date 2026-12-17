package pki

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

var ledgerNow = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

func ledgerWithTwoDevices(t *testing.T) (*Ledger, Issued, Issued, Issued) {
	t.Helper()
	ca, _ := newTestCA(t, DomainProduction)
	l := NewLedger()
	first, err := ca.IssueDevice(testDevice, 30*24*time.Hour, ledgerNow, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ca.IssueDevice(testDevice, 30*24*time.Hour, ledgerNow, nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ca.IssueDevice("ESP32-S3-PKI-000002", 30*24*time.Hour, ledgerNow, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range []Issued{first, second, other} {
		l.RecordIssued(i, ledgerNow)
	}
	return l, first, second, other
}

func TestRevoke(t *testing.T) {
	l, first, _, _ := ledgerWithTwoDevices(t)

	if err := l.Revoke(strings.ToLower(first.Serial), ReasonKeyCompromise, ledgerNow.Add(time.Hour)); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}
	if !l.IsRevoked(first.Serial) || l.IsRevoked("ABCDEF") || l.IsRevoked("nonsense!") {
		t.Fatal("IsRevoked() is wrong")
	}

	if err := l.Revoke(first.Serial, ReasonKeyCompromise, ledgerNow); apperr.CodeOf(err) != "pki_already_revoked" || apperr.KindOf(err) != apperr.KindConflict {
		t.Errorf("revoking twice: %v", err)
	}
	if err := l.Revoke("ABCDEF", ReasonKeyCompromise, ledgerNow); apperr.CodeOf(err) != "pki_serial_unknown" || apperr.KindOf(err) != apperr.KindNotFound {
		t.Errorf("an unknown serial number: %v", err)
	}
	if err := l.Revoke("zzz", 0, ledgerNow); apperr.CodeOf(err) != "pki_serial_invalid" {
		t.Errorf("a malformed serial number: %v", err)
	}
	if err := l.Revoke(first.Serial, 2, ledgerNow); apperr.CodeOf(err) != "pki_reason_invalid" {
		t.Errorf("an invalid reason: %v", err)
	}
}

func TestRevokeName(t *testing.T) {
	l, first, second, other := ledgerWithTwoDevices(t)
	if err := l.Revoke(first.Serial, ReasonSuperseded, ledgerNow); err != nil {
		t.Fatal(err)
	}

	n, err := l.RevokeName(string(testDevice), ReasonKeyCompromise, ledgerNow.Add(time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("RevokeName() = %d, %v; only the certificate that is not revoked yet counts", n, err)
	}
	if !l.IsRevoked(second.Serial) || l.IsRevoked(other.Serial) {
		t.Fatal("the other device must not be affected")
	}
	if _, err := l.RevokeName(string(testDevice), 0, ledgerNow); apperr.CodeOf(err) != "pki_name_unknown" {
		t.Errorf("a name without certificates left: %v", err)
	}
	if _, err := l.RevokeName("ESP32-S3-PKI-000009", 0, ledgerNow); apperr.CodeOf(err) != "pki_name_unknown" {
		t.Errorf("an unknown name: %v", err)
	}
	if _, err := l.RevokeName(string(testDevice), 9, ledgerNow); apperr.CodeOf(err) != "pki_reason_invalid" {
		t.Errorf("an invalid reason: %v", err)
	}
	if got := l.Issued(string(testDevice)); len(got) != 2 || got[0].Serial != first.Serial {
		t.Errorf("Issued() = %+v", got)
	}
}

func TestRevocationsAt(t *testing.T) {
	l, first, second, _ := ledgerWithTwoDevices(t)
	for _, i := range []Issued{first, second} {
		if err := l.Revoke(i.Serial, ReasonKeyCompromise, ledgerNow.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}

	got := l.RevocationsAt(ledgerNow.Add(2 * time.Hour))
	if len(got) != 2 || got[0].Serial.Cmp(got[1].Serial) >= 0 || got[0].Reason != ReasonKeyCompromise || !got[0].At.Equal(ledgerNow.Add(time.Hour)) {
		t.Fatalf("RevocationsAt() = %+v; want both, ordered by serial number", got)
	}

	if after := l.RevocationsAt(ledgerNow.Add(40 * 24 * time.Hour)); len(after) != 0 {
		t.Fatalf("revoked certificates that expired long ago must leave the CRL: %+v", after)
	}
	if soon := l.RevocationsAt(ledgerNow.Add(30*24*time.Hour + 12*time.Hour)); len(soon) != 2 {
		t.Fatalf("a certificate that expired a few hours ago must stay on the CRL: %+v", soon)
	}
}

func TestLedgerWriteAndRead(t *testing.T) {
	l, first, _, _ := ledgerWithTwoDevices(t)
	if err := l.Revoke(first.Serial, ReasonSuperseded, ledgerNow); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := l.Write(&buf); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(buf.String(), "\n"); got != 4 {
		t.Fatalf("lines = %d, want 4", got)
	}

	back, err := ReadLedger(&buf)
	if err != nil {
		t.Fatalf("ReadLedger() error = %v", err)
	}
	entries, original := back.Entries(), l.Entries()
	if len(entries) != len(original) {
		t.Fatalf("entries = %d, want %d", len(entries), len(original))
	}
	for i := range entries {
		if entries[i].Type != original[i].Type || entries[i].Serial != original[i].Serial || entries[i].Name != original[i].Name ||
			!entries[i].At.Equal(original[i].At) || !entries[i].NotAfter.Equal(original[i].NotAfter) || entries[i].Reason != original[i].Reason {
			t.Errorf("entry %d differs: %+v vs %+v", i, entries[i], original[i])
		}
	}
	if !back.IsRevoked(first.Serial) {
		t.Error("the revocation must survive writing and reading")
	}
}

func TestReadLedgerRefusesADamagedFile(t *testing.T) {
	bad := map[string]string{
		"not JSON":      "nope\n",
		"unknown field": `{"type":"issued","serial":"1A","extra":1}` + "\n",
		"unknown type":  `{"type":"deleted","serial":"1A"}` + "\n",
		"bad serial":    `{"type":"issued","serial":"xyz"}` + "\n",
		"no serial":     `{"type":"issued"}` + "\n",
		"one bad line":  `{"type":"issued","serial":"1A"}` + "\nnope\n",
	}
	for name, text := range bad {
		if _, err := ReadLedger(strings.NewReader(text)); apperr.CodeOf(err) != "pki_ledger_invalid" {
			t.Errorf("%s: err = %v, want pki_ledger_invalid", name, err)
		}
	}

	l, err := ReadLedger(strings.NewReader("\n  \n" + `{"type":"issued","serial":"1a","kind":"device","name":"X"}` + "\n\n"))
	if err != nil || len(l.Entries()) != 1 {
		t.Fatalf("blank lines must be skipped: %v, %v", l, err)
	}
}
