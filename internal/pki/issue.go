package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"net/url"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const maxCSRBytes = 4096

const maxServerHosts = 5

// Issued is a certificate that was just issued.
type Issued struct {
	// Kind and Name say what the certificate identifies. For a server
	// certificate Name is the first host name.
	Kind Kind
	Name string

	// Serial is the serial number in upper-case hexadecimal.
	Serial string

	// Cert is the certificate and CertPEM its PEM form.
	Cert    *x509.Certificate
	CertPEM []byte

	// KeyPEM is the private key, when the CA generated it (PKCS #8, PEM). It is
	// empty when the certificate was made for a CSR.
	KeyPEM []byte
}

func (ca *CA) checkValidity(validity time.Duration, max time.Duration, now time.Time) error {
	if validity < MinValidity || validity > max {
		return invalidf("pki_validity_invalid", "the validity is outside the allowed range for this kind of certificate")
	}
	if now.Add(validity).After(ca.Cert.NotAfter) {
		return invalidf("pki_validity_exceeds_ca", "the certificate would outlive the CA certificate")
	}
	return nil
}

func (ca *CA) deviceKind() Kind {
	if ca.Domain == DomainSimulator {
		return KindSimulatedDevice
	}
	return KindDevice
}

// leaf creates a certificate for the given public key.
func (ca *CA) leaf(tmpl *x509.Certificate, pub any, random io.Reader, now time.Time, validity time.Duration) (*x509.Certificate, []byte, error) {
	serial, err := randomSerial(random)
	if err != nil {
		return nil, nil, err
	}
	tmpl.SerialNumber = serial
	tmpl.NotBefore = now.Add(-clockSkew).UTC()
	tmpl.NotAfter = now.Add(validity).UTC()
	tmpl.BasicConstraintsValid = true
	tmpl.IsCA = false
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature

	der, err := x509.CreateCertificate(random, tmpl, ca.Cert, pub, ca.key)
	if err != nil {
		return nil, nil, apperr.Wrap(apperr.KindInternal, "pki_sign_failed", "could not sign the certificate", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, apperr.Wrap(apperr.KindInternal, "pki_sign_failed", "could not read the certificate", err)
	}
	return cert, certPEM(der), nil
}

func (ca *CA) identityTemplate(kind Kind, name string) *x509.Certificate {
	return &x509.Certificate{
		Subject:     pkix.Name{CommonName: name, Organization: []string{organization}},
		URIs:        []*url.URL{identityURI(kind, name)},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
}

func newKey(random io.Reader) (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), random)
	if err != nil {
		return nil, nil, apperr.Wrap(apperr.KindInternal, "pki_key_failed", "could not generate a key", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, apperr.Wrap(apperr.KindInternal, "pki_key_failed", "could not encode the key", err)
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// IssueDevice issues a certificate for a device with a key that the CA
// generates. Use it for the simulator and for provisioning in the factory; a
// device that can make its own key should send a CSR to SignDeviceCSR instead,
// so its private key never leaves it. A nil random uses crypto/rand.
func (ca *CA) IssueDevice(id devices.DeviceID, validity time.Duration, now time.Time, random io.Reader) (Issued, error) {
	if err := id.Validate(); err != nil {
		return Issued{}, err
	}
	if err := ca.checkValidity(validity, MaxDeviceValidity, now); err != nil {
		return Issued{}, err
	}
	if random == nil {
		random = rand.Reader
	}

	key, keyPEM, err := newKey(random)
	if err != nil {
		return Issued{}, err
	}
	kind := ca.deviceKind()
	cert, certPEMData, err := ca.leaf(ca.identityTemplate(kind, string(id)), &key.PublicKey, random, now, validity)
	if err != nil {
		return Issued{}, err
	}
	return Issued{Kind: kind, Name: string(id), Serial: SerialHex(cert.SerialNumber), Cert: cert, CertPEM: certPEMData, KeyPEM: keyPEM}, nil
}

// SignDeviceCSR issues a certificate for the public key in a certificate
// signing request. The request must be signed with its own key, use an
// ECDSA P-256 key and name the device ID as its common name. Everything else
// in the request (alternative names, extensions) is ignored: the identity of
// the certificate comes from id, never from what the device asked for.
func (ca *CA) SignDeviceCSR(csrPEM []byte, id devices.DeviceID, validity time.Duration, now time.Time, random io.Reader) (Issued, error) {
	if err := id.Validate(); err != nil {
		return Issued{}, err
	}
	if err := ca.checkValidity(validity, MaxDeviceValidity, now); err != nil {
		return Issued{}, err
	}
	if len(csrPEM) == 0 || len(csrPEM) > maxCSRBytes {
		return Issued{}, invalidf("pki_csr_invalid", "the certificate request is empty or too large")
	}
	block, _ := pem.Decode(csrPEM)
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		return Issued{}, invalidf("pki_csr_invalid", "no PEM encoded certificate request was found")
	}
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return Issued{}, invalidf("pki_csr_invalid", "the certificate request cannot be read")
	}
	if err := csr.CheckSignature(); err != nil {
		return Issued{}, invalidf("pki_csr_invalid", "the signature of the certificate request is not valid")
	}
	pub, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return Issued{}, invalidf("pki_csr_invalid", "the key of the certificate request must be an ECDSA P-256 key")
	}
	if csr.Subject.CommonName != string(id) {
		return Issued{}, invalidf("pki_csr_mismatch", "the common name of the certificate request is not the device ID")
	}
	if random == nil {
		random = rand.Reader
	}

	kind := ca.deviceKind()
	cert, certPEMData, err := ca.leaf(ca.identityTemplate(kind, string(id)), pub, random, now, validity)
	if err != nil {
		return Issued{}, err
	}
	return Issued{Kind: kind, Name: string(id), Serial: SerialHex(cert.SerialNumber), Cert: cert, CertPEM: certPEMData}, nil
}

// IssueService issues a certificate for one of our own services, for example
// tgs-worker, with a key that the CA generates. The name must be tgs- followed
// by lower-case letters, digits and hyphens, which no device ID can be.
func (ca *CA) IssueService(name string, validity time.Duration, now time.Time, random io.Reader) (Issued, error) {
	if !servicePattern.MatchString(name) {
		return Issued{}, invalidf("pki_name_invalid", "a service name is tgs- followed by lower-case letters, digits and hyphens")
	}
	if err := ca.checkValidity(validity, MaxServiceValidity, now); err != nil {
		return Issued{}, err
	}
	if random == nil {
		random = rand.Reader
	}

	key, keyPEM, err := newKey(random)
	if err != nil {
		return Issued{}, err
	}
	cert, certPEMData, err := ca.leaf(ca.identityTemplate(KindService, name), &key.PublicKey, random, now, validity)
	if err != nil {
		return Issued{}, err
	}
	return Issued{Kind: KindService, Name: name, Serial: SerialHex(cert.SerialNumber), Cert: cert, CertPEM: certPEMData, KeyPEM: keyPEM}, nil
}

// IssueServer issues the server certificate of the broker for the given host
// names, with a key that the CA generates. It can only be used to prove the
// identity of a server, never to sign in as a device or a service.
func (ca *CA) IssueServer(hosts []string, validity time.Duration, now time.Time, random io.Reader) (Issued, error) {
	if len(hosts) == 0 || len(hosts) > maxServerHosts {
		return Issued{}, invalidf("pki_name_invalid", "give 1 to 5 host names")
	}
	for _, h := range hosts {
		if !hostPattern.MatchString(h) {
			return Issued{}, invalidf("pki_name_invalid", "a host name is not valid: use lower-case letters, digits, dots and hyphens")
		}
	}
	if err := ca.checkValidity(validity, MaxServiceValidity, now); err != nil {
		return Issued{}, err
	}
	if random == nil {
		random = rand.Reader
	}

	key, keyPEM, err := newKey(random)
	if err != nil {
		return Issued{}, err
	}
	tmpl := &x509.Certificate{
		Subject:     pkix.Name{CommonName: hosts[0], Organization: []string{organization}},
		DNSNames:    append([]string(nil), hosts...),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	cert, certPEMData, err := ca.leaf(tmpl, &key.PublicKey, random, now, validity)
	if err != nil {
		return Issued{}, err
	}
	return Issued{Kind: KindServer, Name: hosts[0], Serial: SerialHex(cert.SerialNumber), Cert: cert, CertPEM: certPEMData, KeyPEM: keyPEM}, nil
}
