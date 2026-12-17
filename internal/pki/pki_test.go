package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const testDevice devices.DeviceID = "ESP32-S3-PKI-000001"

func newTestCA(t *testing.T, domain Domain) (*CA, time.Time) {
	t.Helper()
	now := time.Now()
	ca, err := NewCA(domain, "TANZIL Test CA", DefaultCAValidity, now, nil)
	if err != nil {
		t.Fatalf("NewCA() error = %v", err)
	}
	return ca, now
}

func code(err error) string { return apperr.CodeOf(err) }

func TestNewCA(t *testing.T) {
	ca, now := newTestCA(t, DomainProduction)
	c := ca.Cert

	if !c.IsCA || !c.BasicConstraintsValid || c.MaxPathLen != 0 || !c.MaxPathLenZero {
		t.Errorf("the CA must be a CA that cannot have sub-CAs: IsCA=%v path=%d zero=%v", c.IsCA, c.MaxPathLen, c.MaxPathLenZero)
	}
	if c.KeyUsage != x509.KeyUsageCertSign|x509.KeyUsageCRLSign {
		t.Errorf("key usage = %v, want certificate and CRL signing only", c.KeyUsage)
	}
	if d, err := DomainOf(c); err != nil || d != DomainProduction || ca.Domain != DomainProduction {
		t.Errorf("domain = %q, %v", d, err)
	}
	if c.Subject.CommonName != "TANZIL Test CA" || len(c.SubjectKeyId) == 0 {
		t.Errorf("subject = %v, subject key ID %x", c.Subject, c.SubjectKeyId)
	}
	if !c.NotBefore.Before(now) || c.NotAfter.Before(now.Add(DefaultCAValidity-time.Minute)) || c.SerialNumber.Sign() <= 0 {
		t.Errorf("validity %v to %v, serial %v", c.NotBefore, c.NotAfter, c.SerialNumber)
	}
	if key, ok := c.PublicKey.(*ecdsa.PublicKey); !ok || key.Curve != elliptic.P256() {
		t.Errorf("the CA key must be ECDSA P-256, got %T", c.PublicKey)
	}

	other, _ := newTestCA(t, DomainProduction)
	if other.Cert.SerialNumber.Cmp(c.SerialNumber) == 0 {
		t.Error("two CAs must not share a serial number")
	}
}

func TestNewCAValidation(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name     string
		domain   Domain
		caName   string
		validity time.Duration
		code     string
	}{
		{"unknown domain", "staging", "CA", time.Hour * 48, "pki_domain_invalid"},
		{"no name", DomainProduction, "", time.Hour * 48, "pki_name_invalid"},
		{"name with a control character", DomainProduction, "CA\n", time.Hour * 48, "pki_name_invalid"},
		{"name too long", DomainProduction, strings.Repeat("a", 65), time.Hour * 48, "pki_name_invalid"},
		{"validity too short", DomainProduction, "CA", time.Hour, "pki_validity_invalid"},
		{"validity too long", DomainProduction, "CA", MaxCAValidity + time.Hour, "pki_validity_invalid"},
	}
	for _, tt := range tests {
		if _, err := NewCA(tt.domain, tt.caName, tt.validity, now, nil); code(err) != tt.code || apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid/%s", tt.name, err, tt.code)
		}
	}
}

func TestLoadCARoundTrip(t *testing.T) {
	ca, _ := newTestCA(t, DomainSimulator)
	keyPEM, err := ca.KeyPEM()
	if err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadCA(ca.CertPEM(), keyPEM)
	if err != nil || loaded.Domain != DomainSimulator || !loaded.Cert.Equal(ca.Cert) {
		t.Fatalf("LoadCA() = %+v, %v", loaded, err)
	}
	issued, err := loaded.IssueDevice(testDevice, time.Hour*48, time.Now(), nil)
	if err != nil {
		t.Fatalf("a loaded CA must be able to issue certificates: %v", err)
	}
	if err := issued.Cert.CheckSignatureFrom(ca.Cert); err != nil {
		t.Fatalf("the certificate must be signed by the original CA: %v", err)
	}
}

func TestLoadCARefusesBadInput(t *testing.T) {
	ca, now := newTestCA(t, DomainProduction)
	keyPEM, _ := ca.KeyPEM()
	other, _ := newTestCA(t, DomainProduction)
	otherKey, _ := other.KeyPEM()

	leaf, err := ca.IssueDevice(testDevice, time.Hour*48, now, nil)
	if err != nil {
		t.Fatal(err)
	}

	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	rsaDER, _ := x509.MarshalPKCS8PrivateKey(rsaKey)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	p384DER, _ := x509.MarshalPKCS8PrivateKey(p384)

	tests := []struct {
		name    string
		certPEM []byte
		keyPEM  []byte
		code    string
	}{
		{"no certificate", nil, keyPEM, "pki_pem_invalid"},
		{"a key instead of a certificate", keyPEM, keyPEM, "pki_pem_invalid"},
		{"an end-entity certificate", leaf.CertPEM, keyPEM, "pki_ca_invalid"},
		{"no key", ca.CertPEM(), nil, "pki_key_invalid"},
		{"the key of another CA", ca.CertPEM(), otherKey, "pki_key_invalid"},
		{"an RSA key", ca.CertPEM(), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: rsaDER}), "pki_key_invalid"},
		{"a P-384 key", ca.CertPEM(), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: p384DER}), "pki_key_invalid"},
		{"garbage key", ca.CertPEM(), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("nope")}), "pki_key_invalid"},
	}
	for _, tt := range tests {
		if _, err := LoadCA(tt.certPEM, tt.keyPEM); code(err) != tt.code {
			t.Errorf("%s: err = %v, want %s", tt.name, err, tt.code)
		}
	}
}

func TestSerialNumbers(t *testing.T) {
	n, err := ParseSerial(" 0a1b2c ")
	if err != nil || SerialHex(n) != "A1B2C" {
		t.Fatalf("ParseSerial() = %v, %v", n, err)
	}
	for _, bad := range []string{"", "0", "xyz", "-5", strings.Repeat("f", 41)} {
		if _, err := ParseSerial(bad); code(err) != "pki_serial_invalid" {
			t.Errorf("ParseSerial(%q) = %v", bad, err)
		}
	}
}

func TestIssueDevice(t *testing.T) {
	ca, now := newTestCA(t, DomainProduction)
	issued, err := ca.IssueDevice(testDevice, DefaultDeviceValidity, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := issued.Cert

	if c.Subject.CommonName != string(testDevice) || c.IsCA || !c.BasicConstraintsValid {
		t.Errorf("subject %v, IsCA %v", c.Subject, c.IsCA)
	}
	if len(c.ExtKeyUsage) != 1 || c.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth || c.KeyUsage != x509.KeyUsageDigitalSignature {
		t.Errorf("usage %v / %v; a device certificate may only sign in as a client", c.KeyUsage, c.ExtKeyUsage)
	}
	if len(c.URIs) != 1 || c.URIs[0].String() != "urn:tgs:device:ESP32-S3-PKI-000001" || len(c.DNSNames) != 0 {
		t.Errorf("names: URIs %v, DNS %v", c.URIs, c.DNSNames)
	}
	if c.NotAfter.Sub(now) < DefaultDeviceValidity-time.Minute || c.NotAfter.Sub(now) > DefaultDeviceValidity+time.Minute || !c.NotBefore.Before(now) {
		t.Errorf("validity %v to %v", c.NotBefore, c.NotAfter)
	}
	if issued.Kind != KindDevice || issued.Name != string(testDevice) || issued.Serial != SerialHex(c.SerialNumber) {
		t.Errorf("issued = %+v", issued)
	}
	if err := c.CheckSignatureFrom(ca.Cert); err != nil {
		t.Errorf("signature: %v", err)
	}

	block, _ := pem.Decode(issued.KeyPEM)
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if key, ok := parsed.(*ecdsa.PrivateKey); !ok || !key.PublicKey.Equal(c.PublicKey) {
		t.Error("the private key must belong to the certificate")
	}
	if parsedCert, err := ParseCertificatePEM(issued.CertPEM); err != nil || !parsedCert.Equal(c) {
		t.Errorf("CertPEM must hold the certificate: %v", err)
	}

	id, err := IdentityOf(c)
	if err != nil || id.Kind != KindDevice || id.Name != string(testDevice) || id.Simulated() {
		t.Fatalf("IdentityOf() = %+v, %v", id, err)
	}
	if dev, ok := id.DeviceID(); !ok || dev != testDevice {
		t.Errorf("DeviceID() = %q, %v", dev, ok)
	}
}

func TestASimulatorCAIssuesSimulatedDevices(t *testing.T) {
	ca, now := newTestCA(t, DomainSimulator)
	issued, err := ca.IssueDevice(testDevice, time.Hour*48, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if issued.Kind != KindSimulatedDevice || issued.Cert.URIs[0].String() != "urn:tgs:simulated-device:ESP32-S3-PKI-000001" {
		t.Fatalf("issued = %+v, URI %v", issued, issued.Cert.URIs)
	}
	id, err := IdentityOf(issued.Cert)
	if err != nil || !id.Simulated() {
		t.Fatalf("IdentityOf() = %+v, %v", id, err)
	}
}

func TestIssueDeviceRefusals(t *testing.T) {
	ca, now := newTestCA(t, DomainProduction)

	if _, err := ca.IssueDevice("bad", time.Hour*48, now, nil); code(err) != "device_id_invalid" {
		t.Errorf("an invalid device ID: %v", err)
	}
	for _, validity := range []time.Duration{0, -time.Hour, time.Minute, MaxDeviceValidity + time.Hour} {
		if _, err := ca.IssueDevice(testDevice, validity, now, nil); code(err) != "pki_validity_invalid" {
			t.Errorf("validity %v: %v", validity, err)
		}
	}

	short, err := NewCA(DomainProduction, "Short CA", 30*24*time.Hour, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := short.IssueDevice(testDevice, 60*24*time.Hour, now, nil); code(err) != "pki_validity_exceeds_ca" {
		t.Errorf("a certificate that outlives its CA: %v", err)
	}
	if _, err := short.IssueDevice(testDevice, 10*24*time.Hour, now, nil); err != nil {
		t.Errorf("a certificate inside the CA validity: %v", err)
	}
}

func newCSR(t *testing.T, key any, cn string, mutate func(*x509.CertificateRequest)) []byte {
	t.Helper()
	tmpl := &x509.CertificateRequest{Subject: pkix.Name{CommonName: cn}}
	if mutate != nil {
		mutate(tmpl)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

func TestSignDeviceCSR(t *testing.T) {
	ca, now := newTestCA(t, DomainProduction)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	csr := newCSR(t, key, string(testDevice), nil)
	issued, err := ca.SignDeviceCSR(csr, testDevice, time.Hour*48, now, nil)
	if err != nil {
		t.Fatalf("SignDeviceCSR() error = %v", err)
	}
	if !key.PublicKey.Equal(issued.Cert.PublicKey) || len(issued.KeyPEM) != 0 || issued.Kind != KindDevice {
		t.Fatalf("the certificate must carry the device's key and no private key may be returned: %+v", issued)
	}

	greedy := newCSR(t, key, string(testDevice), func(r *x509.CertificateRequest) {
		r.DNSNames = []string{"broker.example.org"}
		r.EmailAddresses = []string{"admin@example.org"}
		r.IPAddresses = []net.IP{net.ParseIP("10.0.0.1")}
	})
	issued, err = ca.SignDeviceCSR(greedy, testDevice, time.Hour*48, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := issued.Cert
	if len(c.DNSNames) != 0 || len(c.EmailAddresses) != 0 || len(c.IPAddresses) != 0 || len(c.URIs) != 1 || c.IsCA {
		t.Fatalf("names the device asked for must be ignored: DNS %v, e-mail %v, IP %v, URIs %v", c.DNSNames, c.EmailAddresses, c.IPAddresses, c.URIs)
	}
}

func TestSignDeviceCSRRefusals(t *testing.T) {
	ca, now := newTestCA(t, DomainProduction)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)

	good := newCSR(t, key, string(testDevice), nil)
	block, _ := pem.Decode(good)
	tampered := append([]byte(nil), block.Bytes...)
	tampered[len(tampered)-5] ^= 0xff

	tests := []struct {
		name string
		csr  []byte
		id   devices.DeviceID
		code string
	}{
		{"nothing", nil, testDevice, "pki_csr_invalid"},
		{"too large", []byte(strings.Repeat("a", 5000)), testDevice, "pki_csr_invalid"},
		{"not PEM", []byte("nope"), testDevice, "pki_csr_invalid"},
		{"a certificate instead of a request", ca.CertPEM(), testDevice, "pki_csr_invalid"},
		{"a bad signature", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: tampered}), testDevice, "pki_csr_invalid"},
		{"a P-384 key", newCSR(t, p384, string(testDevice), nil), testDevice, "pki_csr_invalid"},
		{"an RSA key", newCSR(t, rsaKey, string(testDevice), nil), testDevice, "pki_csr_invalid"},
		{"another device's name", newCSR(t, key, "ESP32-S3-PKI-000002", nil), testDevice, "pki_csr_mismatch"},
		{"no name", newCSR(t, key, "", nil), testDevice, "pki_csr_mismatch"},
		{"an invalid device ID", good, "bad", "device_id_invalid"},
	}
	for _, tt := range tests {
		if _, err := ca.SignDeviceCSR(tt.csr, tt.id, time.Hour*48, now, nil); code(err) != tt.code {
			t.Errorf("%s: err = %v, want %s", tt.name, err, tt.code)
		}
	}
	if _, err := ca.SignDeviceCSR(good, testDevice, 0, now, nil); code(err) != "pki_validity_invalid" {
		t.Errorf("no validity: %v", err)
	}
}

func TestIssueService(t *testing.T) {
	ca, now := newTestCA(t, DomainProduction)
	issued, err := ca.IssueService("tgs-worker", DefaultServiceValidity, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	id, err := IdentityOf(issued.Cert)
	if err != nil || id.Kind != KindService || id.Name != "tgs-worker" || id.Simulated() {
		t.Fatalf("IdentityOf() = %+v, %v", id, err)
	}
	if _, ok := id.DeviceID(); ok {
		t.Error("a service is not a device")
	}
	if issued.Cert.Subject.CommonName != "tgs-worker" || issued.Kind != KindService || len(issued.KeyPEM) == 0 {
		t.Errorf("issued = %+v", issued)
	}

	for _, name := range []string{"", "worker", "tgs-", "tgs-Worker", "tgs--x-", "tgs-" + strings.Repeat("a", 40), "ESP32-S3-PKI-000001", "tgs-wor ker"} {
		if _, err := ca.IssueService(name, time.Hour*48, now, nil); code(err) != "pki_name_invalid" {
			t.Errorf("IssueService(%q) = %v", name, err)
		}
	}
	if _, err := ca.IssueService("tgs-worker", MaxServiceValidity+time.Hour, now, nil); code(err) != "pki_validity_invalid" {
		t.Errorf("too long: %v", err)
	}
}

func TestNoDeviceIDCanBeAServiceName(t *testing.T) {
	for _, id := range []string{"ESP32-S3-SIM-000001", "TGS-WORKER", "A234567", "0000000"} {
		if _, err := devices.ParseDeviceID(id); err == nil && servicePattern.MatchString(id) {
			t.Errorf("%q is both a device ID and a service name", id)
		}
	}
	if _, err := devices.ParseDeviceID("tgs-worker"); err == nil {
		t.Error("tgs-worker must not be a valid device ID, or a device could take the worker's place on the broker")
	}
}

func TestIssueServer(t *testing.T) {
	ca, now := newTestCA(t, DomainProduction)
	issued, err := ca.IssueServer([]string{"broker.example.org", "mqtt.example.org"}, DefaultServiceValidity, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := issued.Cert
	if c.Subject.CommonName != "broker.example.org" || len(c.DNSNames) != 2 || len(c.URIs) != 0 || issued.Kind != KindServer || c.IsCA {
		t.Fatalf("certificate = %v, DNS %v", c.Subject, c.DNSNames)
	}
	if len(c.ExtKeyUsage) != 1 || c.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Fatalf("a server certificate may only prove the identity of a server: %v", c.ExtKeyUsage)
	}

	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	if _, err := c.Verify(x509.VerifyOptions{Roots: roots, DNSName: "mqtt.example.org", CurrentTime: now}); err != nil {
		t.Fatalf("a client must be able to verify the broker: %v", err)
	}
	if _, err := IdentityOf(c); code(err) != "pki_identity_invalid" {
		t.Errorf("a server certificate must not carry a TANZIL identity: %v", err)
	}

	for _, hosts := range [][]string{nil, {}, {"UPPER.example.org"}, {"has space"}, {""}, {"a.example.org", "b", "c", "d", "e", "f"}, {"-bad.example.org"}} {
		if _, err := ca.IssueServer(hosts, time.Hour*48, now, nil); code(err) != "pki_name_invalid" {
			t.Errorf("IssueServer(%v) = %v", hosts, err)
		}
	}
}

func TestIdentityOfRefusesOddCertificates(t *testing.T) {
	ca, now := newTestCA(t, DomainProduction)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	make := func(mutate func(*x509.Certificate)) *x509.Certificate {
		tmpl := ca.identityTemplate(KindDevice, string(testDevice))
		mutate(tmpl)
		cert, _, err := ca.leaf(tmpl, &key.PublicKey, rand.Reader, now, time.Hour*48)
		if err != nil {
			t.Fatal(err)
		}
		return cert
	}

	tests := map[string]func(*x509.Certificate){
		"no URI":                  func(c *x509.Certificate) { c.URIs = nil },
		"two URIs":                func(c *x509.Certificate) { c.URIs = append(c.URIs, identityURI(KindDevice, "ESP32-S3-PKI-000002")) },
		"a common name that differs": func(c *x509.Certificate) { c.Subject.CommonName = "ESP32-S3-PKI-000002" },
		"an unknown kind":         func(c *x509.Certificate) { c.URIs = []*urlURL{identityURI("admin", string(testDevice))} },
		"a device with a bad ID":  func(c *x509.Certificate) { c.URIs = []*urlURL{identityURI(KindDevice, "bad")}; c.Subject.CommonName = "bad" },
		"a service with a device ID": func(c *x509.Certificate) { c.URIs = []*urlURL{identityURI(KindService, string(testDevice))} },
	}
	for name, mutate := range tests {
		if _, err := IdentityOf(make(mutate)); code(err) != "pki_identity_invalid" {
			t.Errorf("%s: err = %v, want pki_identity_invalid", name, err)
		}
	}
}

var _ = big.NewInt
