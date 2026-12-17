// Package pki issues and checks the X.509 certificates of devices, services and
// the broker, using only the Go standard library.
//
// A CA belongs to one domain: production, or simulator. A certificate of a
// simulator CA names a simulated device and can never pass as a real one, and
// the other way round (decision D-007). A device certificate carries the device
// ID as its common name and as the URI urn:tgs:device:{id} (simulated devices:
// urn:tgs:simulated-device:{id}), may only be used to sign in as a client, and
// is not a CA. See docs/device-security.md.
package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// Domain says what a CA may vouch for.
type Domain string

// DomainProduction is the CA of real devices.
const DomainProduction Domain = "production"

// DomainSimulator is the CA of simulated devices.
const DomainSimulator Domain = "simulator"

// Valid reports whether d is a known domain.
func (d Domain) Valid() bool { return d == DomainProduction || d == DomainSimulator }

// Kind is what a certificate identifies.
type Kind string

// KindDevice is a real device.
const KindDevice Kind = "device"

// KindSimulatedDevice is a simulated device.
const KindSimulatedDevice Kind = "simulated-device"

// KindService is one of our own services, for example the worker.
const KindService Kind = "service"

// KindServer is the broker's server certificate. It has no identity URI.
const KindServer Kind = "server"

const clockSkew = 5 * time.Minute

const organization = "TANZIL GEO SENTINEL"

// Validity limits. All are PROPOSED.
const (
	MinValidity           = time.Hour
	MaxCAValidity         = 20 * 365 * 24 * time.Hour
	DefaultCAValidity     = 10 * 365 * 24 * time.Hour
	MaxDeviceValidity     = 5 * 365 * 24 * time.Hour
	DefaultDeviceValidity = 2 * 365 * 24 * time.Hour
	MaxServiceValidity    = 2 * 365 * 24 * time.Hour
	DefaultServiceValidity = 365 * 24 * time.Hour
)

var servicePattern = regexp.MustCompile(`^tgs-[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

var hostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)

func invalidf(code, msg string) error {
	return apperr.New(apperr.KindInvalid, code, msg)
}

func checkText(s string, limit int) bool {
	if s == "" || len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// CA is a certificate authority: its certificate and private key.
type CA struct {
	// Domain is what the CA may vouch for. It is also written into the CA
	// certificate (organizational unit), so it survives saving and loading.
	Domain Domain

	// Cert is the CA certificate.
	Cert *x509.Certificate

	key *ecdsa.PrivateKey
}

func randomSerial(random io.Reader) (*big.Int, error) {
	for {
		b := make([]byte, 16)
		if _, err := io.ReadFull(random, b); err != nil {
			return nil, apperr.Wrap(apperr.KindInternal, "pki_entropy_failed", "could not generate a serial number", err)
		}
		b[0] &= 0x7f
		if n := new(big.Int).SetBytes(b); n.Sign() > 0 {
			return n, nil
		}
	}
}

// SerialHex writes a serial number as upper-case hexadecimal.
func SerialHex(n *big.Int) string { return strings.ToUpper(n.Text(16)) }

// ParseSerial reads a serial number written as hexadecimal.
func ParseSerial(s string) (*big.Int, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if s == "" || len(s) > 40 {
		return nil, invalidf("pki_serial_invalid", "the serial number is not valid")
	}
	n, ok := new(big.Int).SetString(s, 16)
	if !ok || n.Sign() <= 0 {
		return nil, invalidf("pki_serial_invalid", "the serial number is not valid")
	}
	return n, nil
}

// NewCA creates a CA: a new P-256 key and a self-signed certificate that may
// only sign end-entity certificates (path length 0). A nil random uses
// crypto/rand.
func NewCA(domain Domain, name string, validity time.Duration, now time.Time, random io.Reader) (*CA, error) {
	if !domain.Valid() {
		return nil, invalidf("pki_domain_invalid", "the domain must be production or simulator")
	}
	if !checkText(name, 64) {
		return nil, invalidf("pki_name_invalid", "the name of the CA must be 1 to 64 printable characters")
	}
	if validity < 24*time.Hour || validity > MaxCAValidity {
		return nil, invalidf("pki_validity_invalid", "a CA must be valid for 1 day to 20 years")
	}
	if random == nil {
		random = rand.Reader
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), random)
	if err != nil {
		return nil, apperr.Wrap(apperr.KindInternal, "pki_key_failed", "could not generate a key", err)
	}
	serial, err := randomSerial(random)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:         name,
			Organization:       []string{organization},
			OrganizationalUnit: []string{string(domain)},
		},
		NotBefore:             now.Add(-clockSkew).UTC(),
		NotAfter:              now.Add(validity).UTC(),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(random, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, apperr.Wrap(apperr.KindInternal, "pki_sign_failed", "could not create the CA certificate", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, apperr.Wrap(apperr.KindInternal, "pki_sign_failed", "could not read the CA certificate", err)
	}
	return &CA{Domain: domain, Cert: cert, key: key}, nil
}

// ParseCertificatePEM reads a single PEM encoded certificate.
func ParseCertificatePEM(data []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, invalidf("pki_pem_invalid", "no PEM encoded certificate was found")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, invalidf("pki_pem_invalid", "the certificate cannot be read")
	}
	return cert, nil
}

func certPEM(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// CertPEM returns the CA certificate in PEM form.
func (ca *CA) CertPEM() []byte { return certPEM(ca.Cert.Raw) }

// KeyPEM returns the CA's private key in PEM form (PKCS #8). Guard it: whoever
// has it can issue certificates.
func (ca *CA) KeyPEM() ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(ca.key)
	if err != nil {
		return nil, apperr.Wrap(apperr.KindInternal, "pki_key_failed", "could not encode the key", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// DomainOf returns the domain written into a CA certificate.
func DomainOf(ca *x509.Certificate) (Domain, error) {
	if len(ca.Subject.OrganizationalUnit) != 1 {
		return "", invalidf("pki_domain_invalid", "the CA certificate does not name its domain")
	}
	d := Domain(ca.Subject.OrganizationalUnit[0])
	if !d.Valid() {
		return "", invalidf("pki_domain_invalid", "the CA certificate names an unknown domain")
	}
	return d, nil
}

// LoadCA reads a CA from its certificate and private key. It checks that the
// certificate is a CA certificate that may sign certificates and CRLs, that it
// names a domain, and that the key belongs to it.
func LoadCA(certPEMData, keyPEMData []byte) (*CA, error) {
	cert, err := ParseCertificatePEM(certPEMData)
	if err != nil {
		return nil, err
	}
	if !cert.IsCA || cert.KeyUsage&x509.KeyUsageCertSign == 0 || cert.KeyUsage&x509.KeyUsageCRLSign == 0 {
		return nil, invalidf("pki_ca_invalid", "the certificate is not a CA certificate")
	}
	domain, err := DomainOf(cert)
	if err != nil {
		return nil, err
	}

	block, _ := pem.Decode(keyPEMData)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, invalidf("pki_key_invalid", "no PEM encoded private key was found")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, invalidf("pki_key_invalid", "the private key cannot be read")
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, invalidf("pki_key_invalid", "the private key must be an ECDSA P-256 key")
	}
	if !key.PublicKey.Equal(cert.PublicKey) {
		return nil, invalidf("pki_key_invalid", "the private key does not belong to the certificate")
	}
	return &CA{Domain: domain, Cert: cert, key: key}, nil
}

// Identity is who a certificate says it is.
type Identity struct {
	Kind Kind
	Name string
}

func identityURI(kind Kind, name string) *url.URL {
	return &url.URL{Scheme: "urn", Opaque: "tgs:" + string(kind) + ":" + name}
}

func parseIdentityURI(u *url.URL) (Kind, string, bool) {
	if u.Scheme != "urn" || !strings.HasPrefix(u.Opaque, "tgs:") {
		return "", "", false
	}
	parts := strings.SplitN(strings.TrimPrefix(u.Opaque, "tgs:"), ":", 2)
	if len(parts) != 2 || parts[1] == "" {
		return "", "", false
	}
	return Kind(parts[0]), parts[1], true
}

// DeviceID returns the device a device certificate belongs to. ok is false for
// the certificate of a service.
func (i Identity) DeviceID() (devices.DeviceID, bool) {
	if i.Kind != KindDevice && i.Kind != KindSimulatedDevice {
		return "", false
	}
	return devices.DeviceID(i.Name), true
}

// Simulated reports whether the identity is a simulated device.
func (i Identity) Simulated() bool { return i.Kind == KindSimulatedDevice }

// IdentityOf reads the identity out of a certificate: exactly one URI of the
// form urn:tgs:{kind}:{name}, with a name that fits the kind and that is also
// the common name.
func IdentityOf(cert *x509.Certificate) (Identity, error) {
	bad := func() (Identity, error) {
		return Identity{}, invalidf("pki_identity_invalid", "the certificate does not carry a valid TANZIL identity")
	}
	if len(cert.URIs) != 1 {
		return bad()
	}
	kind, name, ok := parseIdentityURI(cert.URIs[0])
	if !ok || cert.Subject.CommonName != name {
		return bad()
	}
	switch kind {
	case KindDevice, KindSimulatedDevice:
		if _, err := devices.ParseDeviceID(name); err != nil {
			return bad()
		}
	case KindService:
		if !servicePattern.MatchString(name) {
			return bad()
		}
	default:
		return bad()
	}
	return Identity{Kind: kind, Name: name}, nil
}

func describe(i Identity) string { return fmt.Sprintf("%s %s", i.Kind, i.Name) }

var _ = hex.EncodeToString
