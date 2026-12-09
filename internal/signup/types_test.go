package signup

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestNewInviteCode(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 50; i++ {
		code, err := NewInviteCode(nil)
		if err != nil {
			t.Fatal(err)
		}
		if !ValidCodeFormat(code) || !strings.HasPrefix(code, CodePrefix) || len(code) != len(CodePrefix)+43 {
			t.Fatalf("code %q has the wrong shape", code)
		}
		if seen[code] {
			t.Fatalf("code %q was generated twice", code)
		}
		seen[code] = true
	}

	fixed := bytes.NewReader(bytes.Repeat([]byte{0xAB}, 64))
	first, err := NewInviteCode(fixed)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewInviteCode(fixed)
	if err != nil || first != second {
		t.Fatalf("the same bytes must give the same code: %q vs %q (%v)", first, second, err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("entropy source failed") }

func TestNewInviteCodeFailsWithoutEntropy(t *testing.T) {
	if _, err := NewInviteCode(errReader{}); apperr.KindOf(err) != apperr.KindInternal {
		t.Errorf("failing entropy: err = %v, want internal", err)
	}
	if _, err := NewInviteCode(bytes.NewReader([]byte{1, 2, 3})); err == nil {
		t.Error("short entropy must fail")
	}
}

func TestValidCodeFormat(t *testing.T) {
	good, err := NewInviteCode(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ValidCodeFormat(good) {
		t.Fatalf("a generated code must be valid: %q", good)
	}

	bad := []string{
		"", "nope", good[:len(good)-1], good + "x", strings.ToUpper(good),
		"tgsx_" + good[len(CodePrefix):], good + "\n", " " + good, good[:10] + "+" + good[11:],
	}
	for _, code := range bad {
		if ValidCodeFormat(code) {
			t.Errorf("ValidCodeFormat(%q) = true, want false", code)
		}
	}
}

func TestHashCode(t *testing.T) {
	a, b := HashCode("tgsi_a"), HashCode("tgsi_a")
	if len(a) != 32 || !bytes.Equal(a, b) {
		t.Fatalf("hash must be 32 bytes and repeatable: %x vs %x", a, b)
	}
	if bytes.Equal(a, HashCode("tgsi_b")) {
		t.Fatal("different codes must give different hashes")
	}
}

func TestValidateEmail(t *testing.T) {
	valid := map[string]string{
		"farmer@example.org":      "farmer@example.org",
		"New.Admin@Example.ORG":   "new.admin@example.org",
		"a+tag@sub.example.co.in": "a+tag@sub.example.co.in",
	}
	for in, want := range valid {
		got, err := ValidateEmail(in)
		if err != nil || got != want {
			t.Errorf("ValidateEmail(%q) = %q, %v; want %q", in, got, err, want)
		}
	}

	invalid := []string{
		"", "plain", "@example.org", "a@", "a@b", "Name <a@example.org>", "a@example.org, b@example.org",
		"a b@example.org", "a@example.org\n", "a@exa mple.org", strings.Repeat("a", 250) + "@example.org", "a\x00@example.org",
	}
	for _, in := range invalid {
		if _, err := ValidateEmail(in); apperr.CodeOf(err) != "email_invalid" || apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("ValidateEmail(%q) error = %v, want invalid/email_invalid", in, err)
		}
	}
}

func TestValidatePassword(t *testing.T) {
	good := []string{"a-long-enough-password", "123456789012", strings.Repeat("x", 128), "पासवर्ड-बहुत-लंबा-है"}
	for _, pw := range good {
		if err := ValidatePassword(pw, "me@example.org"); err != nil {
			t.Errorf("ValidatePassword(%q) = %v, want nil", pw, err)
		}
	}

	bad := []string{"", "short", "12345678901", strings.Repeat("x", 129), "has\x00nul-in-it-123", "Me@Example.org", "\xff\xfe-invalid-utf8-bytes"}
	for _, pw := range bad {
		if err := ValidatePassword(pw, "me@example.org"); apperr.CodeOf(err) != "password_invalid" {
			t.Errorf("ValidatePassword(%q) = %v, want password_invalid", pw, err)
		}
	}
}

func TestSharedErrors(t *testing.T) {
	if err := InviteInvalid(); apperr.KindOf(err) != apperr.KindInvalid || apperr.CodeOf(err) != "invite_invalid" {
		t.Errorf("InviteInvalid() = %v", err)
	}
	if err := RequestNotFound(); apperr.KindOf(err) != apperr.KindNotFound || apperr.CodeOf(err) != "signup_request_not_found" {
		t.Errorf("RequestNotFound() = %v", err)
	}
}
