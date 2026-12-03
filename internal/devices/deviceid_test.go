package devices

import (
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestParseDeviceIDValid(t *testing.T) {
	valid := []string{
		"ESP32-S3-202611-15-A1B2C3D4E5F6",
		"ESP32-202612-03-24A1B2C3D4E5",
		"ABCDEFGH",
		strings.Repeat("A", 64),
	}
	for _, s := range valid {
		id, err := ParseDeviceID(s)
		if err != nil || id.String() != s {
			t.Errorf("ParseDeviceID(%q) = %q, %v; want valid", s, id, err)
		}
	}
}

func TestParseDeviceIDInvalid(t *testing.T) {
	invalid := map[string]string{
		"empty":            "",
		"too short":        "ABC1234",
		"too long":         strings.Repeat("A", 65),
		"lowercase":        "esp32-s3-202611-15-a1b2c3",
		"space":            "ESP32 S3 202611",
		"underscore":       "ESP32_S3_202611",
		"leading hyphen":   "-ESP32-S3-2026",
		"trailing hyphen":  "ESP32-S3-2026-",
		"double hyphen":    "ESP32--S3-2026",
		"non ascii":        "ÉSP32-S3-202611",
		"newline":          "ESP32-S3-2026\n",
		"slash":            "ESP32/S3/202611",
		"null byte":        "ESP32-S3-20\x0026",
		"only hyphens too": "--------",
	}
	for name, s := range invalid {
		_, err := ParseDeviceID(s)
		if apperr.KindOf(err) != apperr.KindInvalid || apperr.CodeOf(err) != "device_id_invalid" {
			t.Errorf("%s: err = %v, want invalid/device_id_invalid", name, err)
		}
	}
}

func TestErrorMessageDoesNotEchoInput(t *testing.T) {
	_, err := ParseDeviceID("bad input\n")
	if strings.Contains(apperr.MessageOf(err), "bad input") {
		t.Fatalf("message echoes untrusted input: %q", apperr.MessageOf(err))
	}
}
