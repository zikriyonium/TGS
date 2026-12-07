// Package gateways holds the gateway identity type of TANZIL GEO SENTINEL.
package gateways

import (
	"strings"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const minGatewayIDLen = 3

const maxGatewayIDLen = 64

// GatewayID identifies a gateway that forwards telemetry of devices behind it.
// It is public and is not a credential.
//
// Rules (PROPOSED): 3-64 characters from A-Z, 0-9 and '-', not starting or
// ending with '-', and without "--".
type GatewayID string

// ParseGatewayID validates s and returns it as a GatewayID.
func ParseGatewayID(s string) (GatewayID, error) {
	id := GatewayID(s)
	if err := id.Validate(); err != nil {
		return "", err
	}
	return id, nil
}

// Validate reports whether the ID follows the rules above.
func (g GatewayID) Validate() error {
	s := string(g)
	if len(s) < minGatewayIDLen || len(s) > maxGatewayIDLen {
		return errGatewayIDInvalid()
	}
	if s[0] == '-' || s[len(s)-1] == '-' || strings.Contains(s, "--") {
		return errGatewayIDInvalid()
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '-' && !isUpperAlnum(c) {
			return errGatewayIDInvalid()
		}
	}
	return nil
}

// String returns the ID as text.
func (g GatewayID) String() string { return string(g) }

func isUpperAlnum(c byte) bool {
	switch {
	case c >= 'A' && c <= 'Z':
		return true
	case c >= '0' && c <= '9':
		return true
	}
	return false
}

func errGatewayIDInvalid() error {
	return apperr.New(apperr.KindInvalid, "gateway_id_invalid",
		"gateway ID must be 3-64 characters of A-Z, 0-9 and '-', and must not start or end with '-'")
}
