package pki

import (
	"crypto/x509"
	"math/big"
	"testing"
	"time"
)

type fixture struct {
	ca     *CA
	now    time.Time
	device Issued
}

func newFixture(t *testing.T, domain Domain) *fixture {
	t.Helper()
	ca, now := newTestCA(t, domain)
	device, err := ca.IssueDevice(testDevice, 30*24*time.Hour, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{ca: ca, now: now, device: device}
}

func (f *fixture) options() VerifyOptions {
	return VerifyOptions{CA: f.ca.Cert, Domain: f.ca.Domain, Now: f.now}
}

func (f *fixture) crl(t *testing.T, revoked ...Revocation) *x509.RevocationList {
	t.Helper()
	data, err := f.ca.CreateCRL(revoked, 1, f.now, 7*24*time.Hour, nil)
	if err != nil {
		t.Fatalf("CreateCRL() error = %v", err)
	}
	crl, err := ParseCRL(data)
	if err != nil {
		t.Fatal(err)
	}
	return crl
}

func TestVerifyClient(t *testing.T) {
	f := newFixture(t, DomainProduction)

	id, err := VerifyClient(f.device.Cert, f.options())
	if err != nil || id.Kind != KindDevice || id.Name != string(testDevice) {
		t.Fatalf("VerifyClient() = %+v, %v", id, err)
	}

	service, err := f.ca.IssueService("tgs-worker", 30*24*time.Hour, f.now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := VerifyClient(service.Cert, f.options()); err != nil || id.Kind != KindService {
		t.Fatalf("a service certificate: %+v, %v", id, err)
	}
}

func TestVerifyClientChecksTime(t *testing.T) {
	f := newFixture(t, DomainProduction)

	expired := f.options()
	expired.Now = f.now.Add(31 * 24 * time.Hour)
	if _, err := VerifyClient(f.device.Cert, expired); code(err) != "pki_cert_invalid" {
		t.Errorf("an expired certificate: %v", err)
	}

	early := f.options()
	early.Now = f.now.Add(-time.Hour)
	if _, err := VerifyClient(f.device.Cert, early); code(err) != "pki_cert_invalid" {
		t.Errorf("a certificate that is not valid yet: %v", err)
	}

	edge := f.options()
	edge.Now = f.now.Add(-2 * time.Minute)
	if _, err := VerifyClient(f.device.Cert, edge); err != nil {
		t.Errorf("a small difference between clocks must be tolerated: %v", err)
	}
}

func TestVerifyClientChecksTheIssuer(t *testing.T) {
	f := newFixture(t, DomainProduction)
	other := newFixture(t, DomainProduction)

	opt := f.options()
	opt.CA = other.ca.Cert
	if _, err := VerifyClient(f.device.Cert, opt); code(err) != "pki_cert_invalid" {
		t.Errorf("a certificate of another CA: %v", err)
	}
}

func TestSimulatorAndProductionDoNotMix(t *testing.T) {
	prod := newFixture(t, DomainProduction)
	sim := newFixture(t, DomainSimulator)

	if id, err := VerifyClient(sim.device.Cert, sim.options()); err != nil || !id.Simulated() {
		t.Fatalf("the simulator CA must accept its own devices: %+v, %v", id, err)
	}

	crossed := sim.options()
	crossed.Domain = DomainProduction
	if _, err := VerifyClient(sim.device.Cert, crossed); code(err) != "pki_domain_mismatch" {
		t.Errorf("a simulated device against a production verifier: %v", err)
	}
	crossed = prod.options()
	crossed.Domain = DomainSimulator
	if _, err := VerifyClient(prod.device.Cert, crossed); code(err) != "pki_domain_mismatch" {
		t.Errorf("a real device against a simulator verifier: %v", err)
	}

	// Even a simulator CA that is trusted by mistake in a production verifier
	// cannot make a simulated device pass as a real one.
	wrong := sim.options()
	wrong.CA, wrong.Domain = sim.ca.Cert, DomainProduction
	if _, err := VerifyClient(sim.device.Cert, wrong); err == nil {
		t.Error("a simulated device must never be accepted as a real one")
	}
}

func TestOnlyClientCertificatesCanSignIn(t *testing.T) {
	f := newFixture(t, DomainProduction)
	server, err := f.ca.IssueServer([]string{"broker.example.org"}, 30*24*time.Hour, f.now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyClient(server.Cert, f.options()); code(err) != "pki_cert_invalid" {
		t.Errorf("a server certificate must not sign in as a client: %v", err)
	}
	if _, err := VerifyClient(f.ca.Cert, f.options()); err == nil {
		t.Error("the CA certificate must not sign in as a client")
	}
}

func TestRevocation(t *testing.T) {
	f := newFixture(t, DomainProduction)
	other, err := f.ca.IssueDevice("ESP32-S3-PKI-000002", 30*24*time.Hour, f.now, nil)
	if err != nil {
		t.Fatal(err)
	}

	opt := f.options()
	opt.RequireCRL = true
	opt.CRL = f.crl(t, Revocation{Serial: f.device.Cert.SerialNumber, At: f.now, Reason: ReasonKeyCompromise})

	if _, err := VerifyClient(f.device.Cert, opt); code(err) != "pki_cert_revoked" {
		t.Errorf("a revoked certificate: %v", err)
	}
	if id, err := VerifyClient(other.Cert, opt); err != nil || id.Name != "ESP32-S3-PKI-000002" {
		t.Errorf("another device must not be affected: %+v, %v", id, err)
	}

	opt.CRL = f.crl(t)
	if _, err := VerifyClient(f.device.Cert, opt); err != nil {
		t.Errorf("an empty CRL revokes nothing: %v", err)
	}
}

func TestACrlThatCannotBeTrustedFailsClosed(t *testing.T) {
	f := newFixture(t, DomainProduction)

	missing := f.options()
	missing.RequireCRL = true
	if _, err := VerifyClient(f.device.Cert, missing); code(err) != "pki_crl_missing" {
		t.Errorf("a missing CRL that is required: %v", err)
	}
	if _, err := VerifyClient(f.device.Cert, f.options()); err != nil {
		t.Errorf("a missing CRL that is not required: %v", err)
	}

	stale := f.options()
	stale.CRL = f.crl(t)
	stale.Now = f.now.Add(8 * 24 * time.Hour)
	stale.CA = f.ca.Cert
	if _, err := VerifyClient(f.device.Cert, stale); code(err) != "pki_crl_stale" && code(err) != "pki_cert_invalid" {
		t.Errorf("an old CRL: %v", err)
	}

	otherCA := newFixture(t, DomainProduction)
	forged := f.options()
	forged.CRL = otherCA.crl(t)
	if _, err := VerifyClient(f.device.Cert, forged); code(err) != "pki_crl_invalid" {
		t.Errorf("a CRL signed by another CA: %v", err)
	}
}

func TestStaleCRLWithinCertificateValidity(t *testing.T) {
	f := newFixture(t, DomainProduction)
	data, err := f.ca.CreateCRL(nil, 1, f.now, time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	crl, err := ParseCRL(data)
	if err != nil {
		t.Fatal(err)
	}

	opt := f.options()
	opt.CRL = crl
	opt.Now = f.now.Add(2 * time.Hour)
	if _, err := VerifyClient(f.device.Cert, opt); code(err) != "pki_crl_stale" {
		t.Errorf("a CRL that is out of date while the certificate is still valid: %v", err)
	}
}

func TestVerifyClientNeedsItsInputs(t *testing.T) {
	f := newFixture(t, DomainProduction)
	for name, opt := range map[string]VerifyOptions{
		"no CA":     {Domain: DomainProduction, Now: f.now},
		"no domain": {CA: f.ca.Cert, Now: f.now},
		"no time":   {CA: f.ca.Cert, Domain: DomainProduction},
	} {
		if _, err := VerifyClient(f.device.Cert, opt); code(err) != "pki_verify_invalid" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := VerifyClient(nil, f.options()); code(err) != "pki_verify_invalid" {
		t.Errorf("no certificate: %v", err)
	}
}

func TestCRLRoundTrip(t *testing.T) {
	f := newFixture(t, DomainProduction)
	a, b := big.NewInt(0x1234), big.NewInt(0x5678)
	data, err := f.ca.CreateCRL([]Revocation{
		{Serial: a, At: f.now, Reason: ReasonKeyCompromise},
		{Serial: b, At: f.now.Add(time.Minute), Reason: ReasonUnspecified},
	}, 7, f.now, 24*time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}

	crl, err := ParseCRL(data)
	if err != nil {
		t.Fatal(err)
	}
	if crl.Number.Int64() != 7 || len(crl.RevokedCertificateEntries) != 2 {
		t.Fatalf("number %v, entries %d", crl.Number, len(crl.RevokedCertificateEntries))
	}
	if e := crl.RevokedCertificateEntries[0]; e.SerialNumber.Cmp(a) != 0 || e.ReasonCode != ReasonKeyCompromise {
		t.Errorf("first entry = %+v", e)
	}
	if err := crl.CheckSignatureFrom(f.ca.Cert); err != nil {
		t.Errorf("signature: %v", err)
	}
	if !crl.NextUpdate.After(f.now.Add(23*time.Hour)) || crl.NextUpdate.After(f.now.Add(25*time.Hour)) {
		t.Errorf("next update = %v", crl.NextUpdate)
	}
}

func TestCRLRefusals(t *testing.T) {
	f := newFixture(t, DomainProduction)
	one := []Revocation{{Serial: big.NewInt(5), At: f.now}}

	tests := []struct {
		name     string
		revoked  []Revocation
		number   int64
		validity time.Duration
	}{
		{"number 0", one, 0, time.Hour * 24},
		{"negative number", one, -1, time.Hour * 24},
		{"too short", one, 1, time.Minute},
		{"too long", one, 1, MaxCRLValidity + time.Hour},
		{"no serial", []Revocation{{At: f.now}}, 1, time.Hour * 24},
		{"serial 0", []Revocation{{Serial: big.NewInt(0), At: f.now}}, 1, time.Hour * 24},
		{"an invalid reason", []Revocation{{Serial: big.NewInt(5), At: f.now, Reason: 2}}, 1, time.Hour * 24},
	}
	for _, tt := range tests {
		if _, err := f.ca.CreateCRL(tt.revoked, tt.number, f.now, tt.validity, nil); code(err) != "pki_crl_invalid" {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
	if _, err := ParseCRL([]byte("nope")); code(err) != "pki_crl_invalid" {
		t.Errorf("garbage: %v", err)
	}
	if _, err := ParseCRL(f.ca.CertPEM()); code(err) != "pki_crl_invalid" {
		t.Errorf("a certificate instead of a CRL: %v", err)
	}
}

func TestValidReason(t *testing.T) {
	for _, r := range []int{0, 1, 3, 4, 5} {
		if !ValidReason(r) {
			t.Errorf("reason %d must be valid", r)
		}
	}
	for _, r := range []int{-1, 2, 6, 7, 99} {
		if ValidReason(r) {
			t.Errorf("reason %d must not be valid", r)
		}
	}
}
