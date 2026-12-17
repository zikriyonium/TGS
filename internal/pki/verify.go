package pki

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"time"
)

// Reasons for revoking a certificate (RFC 5280 reason codes).
const (
	ReasonUnspecified          = 0
	ReasonKeyCompromise        = 1
	ReasonAffiliationChanged   = 3
	ReasonSuperseded           = 4
	ReasonCessationOfOperation = 5
)

// ValidReason reports whether r is a reason that can be given.
func ValidReason(r int) bool {
	switch r {
	case ReasonUnspecified, ReasonKeyCompromise, ReasonAffiliationChanged, ReasonSuperseded, ReasonCessationOfOperation:
		return true
	}
	return false
}

// Revocation is a revoked certificate.
type Revocation struct {
	Serial *big.Int
	At     time.Time
	Reason int
}

// MinCRLValidity and MaxCRLValidity bound how long a CRL is valid. The broker
// refuses nothing by itself when a CRL gets old, but VerifyClient does, so a
// CRL must be renewed before it expires.
const MinCRLValidity = time.Hour

// MaxCRLValidity is the longest a CRL may be valid.
const MaxCRLValidity = 30 * 24 * time.Hour

// CreateCRL creates a signed CRL in PEM form. number must rise with every CRL
// of the CA.
func (ca *CA) CreateCRL(revoked []Revocation, number int64, now time.Time, validity time.Duration, random io.Reader) ([]byte, error) {
	if number < 1 {
		return nil, invalidf("pki_crl_invalid", "the CRL number must be at least 1")
	}
	if validity < MinCRLValidity || validity > MaxCRLValidity {
		return nil, invalidf("pki_crl_invalid", "a CRL must be valid for 1 hour to 30 days")
	}
	if random == nil {
		random = rand.Reader
	}

	entries := make([]x509.RevocationListEntry, 0, len(revoked))
	for _, r := range revoked {
		if r.Serial == nil || r.Serial.Sign() <= 0 || !ValidReason(r.Reason) {
			return nil, invalidf("pki_crl_invalid", "a revoked certificate has an invalid serial number or reason")
		}
		entries = append(entries, x509.RevocationListEntry{SerialNumber: r.Serial, RevocationTime: r.At.UTC(), ReasonCode: r.Reason})
	}

	tmpl := &x509.RevocationList{
		Number:                    big.NewInt(number),
		ThisUpdate:                now.Add(-time.Minute).UTC(),
		NextUpdate:                now.Add(validity).UTC(),
		RevokedCertificateEntries: entries,
	}
	der, err := x509.CreateRevocationList(random, tmpl, ca.Cert, ca.key)
	if err != nil {
		return nil, invalidf("pki_crl_invalid", "could not create the CRL")
	}
	return pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der}), nil
}

// ParseCRL reads a PEM encoded CRL.
func ParseCRL(data []byte) (*x509.RevocationList, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "X509 CRL" {
		return nil, invalidf("pki_crl_invalid", "no PEM encoded CRL was found")
	}
	crl, err := x509.ParseRevocationList(block.Bytes)
	if err != nil {
		return nil, invalidf("pki_crl_invalid", "the CRL cannot be read")
	}
	return crl, nil
}

// VerifyOptions say what a client certificate has to meet.
type VerifyOptions struct {
	// CA is the CA certificate the client certificate must chain to. Required.
	CA *x509.Certificate

	// Domain is the kind of identities that are accepted: production accepts
	// devices and services, simulator accepts simulated devices and services.
	// The CA certificate must name the same domain. Required.
	Domain Domain

	// Now is the time to check validity against. Required.
	Now time.Time

	// CRL is the list of revoked certificates. The certificate is refused if it
	// is on the list, or if the list is not signed by CA or is out of date.
	CRL *x509.RevocationList

	// RequireCRL refuses every certificate when there is no CRL. Servers
	// should set it.
	RequireCRL bool
}

// VerifyClient checks a client certificate and returns the identity it
// proves: it must chain to the CA, be valid now, be usable for signing in as a
// client, carry a valid TANZIL identity of the accepted domain, and not be
// revoked.
func VerifyClient(cert *x509.Certificate, opt VerifyOptions) (Identity, error) {
	if cert == nil || opt.CA == nil || !opt.Domain.Valid() || opt.Now.IsZero() {
		return Identity{}, invalidf("pki_verify_invalid", "a certificate, a CA, a domain and a time are required")
	}
	caDomain, err := DomainOf(opt.CA)
	if err != nil {
		return Identity{}, err
	}
	if caDomain != opt.Domain {
		return Identity{}, invalidf("pki_domain_mismatch", "the CA belongs to another domain")
	}

	roots := x509.NewCertPool()
	roots.AddCert(opt.CA)
	if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: opt.Now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return Identity{}, invalidf("pki_cert_invalid", "the certificate is not valid: it is expired, not yet valid, not issued by this CA or not meant for signing in")
	}

	id, err := IdentityOf(cert)
	if err != nil {
		return Identity{}, err
	}
	accepted := (opt.Domain == DomainProduction && id.Kind == KindDevice) ||
		(opt.Domain == DomainSimulator && id.Kind == KindSimulatedDevice) ||
		id.Kind == KindService
	if !accepted {
		return Identity{}, invalidf("pki_domain_mismatch", "this kind of identity is not accepted here")
	}

	if opt.CRL == nil {
		if opt.RequireCRL {
			return Identity{}, invalidf("pki_crl_missing", "a CRL is required")
		}
		return id, nil
	}
	if err := opt.CRL.CheckSignatureFrom(opt.CA); err != nil {
		return Identity{}, invalidf("pki_crl_invalid", "the CRL was not signed by the CA")
	}
	if !opt.Now.Before(opt.CRL.NextUpdate) {
		return Identity{}, invalidf("pki_crl_stale", "the CRL is out of date: renew it")
	}
	for _, e := range opt.CRL.RevokedCertificateEntries {
		if e.SerialNumber.Cmp(cert.SerialNumber) == 0 {
			return Identity{}, invalidf("pki_cert_revoked", "the certificate has been revoked")
		}
	}
	return id, nil
}
