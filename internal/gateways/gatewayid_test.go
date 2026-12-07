package gateways

import (
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestParseGatewayID(t *testing.T) {
	for _, s := range []string{"GW-001", "ABC", "GW1", strings.Repeat("A", 64)} {
		if id, err := ParseGatewayID(s); err != nil || id.String() != s {
			t.Errorf("ParseGatewayID(%q) = %q, %v; want valid", s, id, err)
		}
	}

	invalid := []string{
		"", "AB", strings.Repeat("A", 65), "gw-001", "GW 001", "GW_001",
		"-GW001", "GW001-", "GW--001", "GW/001", "GW+001", "GW#", "GW-001\n",
	}
	for _, s := range invalid {
		_, err := ParseGatewayID(s)
		if apperr.KindOf(err) != apperr.KindInvalid || apperr.CodeOf(err) != "gateway_id_invalid" {
			t.Errorf("ParseGatewayID(%q) error = %v, want invalid/gateway_id_invalid", s, err)
		}
	}
}
