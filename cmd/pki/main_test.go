package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type tool struct {
	t   *testing.T
	now time.Time
}

func (tl *tool) run(args ...string) (code int, stdout, stderr string) {
	tl.t.Helper()
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut, func() time.Time { return tl.now })
	return code, out.String(), errOut.String()
}

func (tl *tool) must(args ...string) string {
	tl.t.Helper()
	code, out, errOut := tl.run(args...)
	if code != 0 {
		tl.t.Fatalf("pki %s failed (%d): %s", strings.Join(args, " "), code, errOut)
	}
	return out
}

func newTool(t *testing.T) *tool {
	t.Helper()
	return &tool{t: t, now: time.Now()}
}

func TestTheWholeLifeOfADeviceCertificate(t *testing.T) {
	tl := newTool(t)
	dir := filepath.Join(t.TempDir(), "ca")
	devices := t.TempDir()

	tl.must("ca", "init", "-dir", dir, "-domain", "production", "-name", "TANZIL Test CA", "-days", "3650")
	for name, wantPerm := range map[string]os.FileMode{"ca.key": 0o600, "ca.crt": 0o644, "ledger.jsonl": 0o600} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != wantPerm {
			t.Fatalf("%s: %v, mode %v, want %v", name, err, info, wantPerm)
		}
	}

	out := tl.must("device", "issue", "-dir", dir, "-device", "ESP32-S3-CLI-000001", "-out", devices)
	if !strings.Contains(out, "issued device for ESP32-S3-CLI-000001") {
		t.Fatalf("output = %q", out)
	}
	for name, wantPerm := range map[string]os.FileMode{"ESP32-S3-CLI-000001.crt": 0o644, "ESP32-S3-CLI-000001.key": 0o600} {
		info, err := os.Stat(filepath.Join(devices, name))
		if err != nil || info.Mode().Perm() != wantPerm {
			t.Fatalf("%s: %v, mode %v, want %v", name, err, info, wantPerm)
		}
	}

	cert := filepath.Join(devices, "ESP32-S3-CLI-000001.crt")
	ca := filepath.Join(dir, "ca.crt")
	if out := tl.must("verify", "-ca", ca, "-cert", cert, "-domain", "production"); !strings.Contains(out, "OK: device ESP32-S3-CLI-000001") {
		t.Fatalf("verify output = %q", out)
	}

	crl := filepath.Join(dir, "crl.pem")
	tl.must("crl", "-dir", dir)
	if out := tl.must("verify", "-ca", ca, "-cert", cert, "-domain", "production", "-crl", crl); !strings.Contains(out, "OK:") {
		t.Fatalf("verify with an empty CRL = %q", out)
	}

	out = tl.must("revoke", "-dir", dir, "-device", "ESP32-S3-CLI-000001", "-reason", "1")
	if !strings.Contains(out, "revoked 1 certificate") {
		t.Fatalf("revoke output = %q", out)
	}
	tl.must("crl", "-dir", dir)
	code, _, errOut := tl.run("verify", "-ca", ca, "-cert", cert, "-domain", "production", "-crl", crl)
	if code != 1 || !strings.Contains(errOut, "revoked") {
		t.Fatalf("a revoked certificate: code %d, %q", code, errOut)
	}

	if raw, err := os.ReadFile(filepath.Join(dir, "crl.number")); err != nil || strings.TrimSpace(string(raw)) != "2" {
		t.Fatalf("crl.number = %q (%v), want 2 after two CRLs", raw, err)
	}
}

func TestSigningARequest(t *testing.T) {
	tl := newTool(t)
	dir := filepath.Join(t.TempDir(), "ca")
	tl.must("ca", "init", "-dir", dir, "-domain", "production", "-name", "CA")

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "ESP32-S3-CLI-000002"}}, key)
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	csr := filepath.Join(work, "req.pem")
	if err := os.WriteFile(csr, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), 0o644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(work, "device.crt")
	tl.must("device", "sign", "-dir", dir, "-device", "ESP32-S3-CLI-000002", "-csr", csr, "-out", out)
	if got := tl.must("verify", "-ca", filepath.Join(dir, "ca.crt"), "-cert", out, "-domain", "production"); !strings.Contains(got, "ESP32-S3-CLI-000002") {
		t.Fatalf("verify = %q", got)
	}

	if code, _, errOut := tl.run("device", "sign", "-dir", dir, "-device", "ESP32-S3-CLI-000003", "-csr", csr, "-out", filepath.Join(work, "other.crt")); code != 1 || !strings.Contains(errOut, "common name") {
		t.Fatalf("a request for another device: code %d, %q", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(work, "other.crt")); err == nil {
		t.Fatal("a refused request must not leave a certificate behind")
	}
}

func TestServiceAndServerCertificates(t *testing.T) {
	tl := newTool(t)
	dir := filepath.Join(t.TempDir(), "ca")
	out := t.TempDir()
	tl.must("ca", "init", "-dir", dir, "-domain", "production", "-name", "CA")

	tl.must("service", "issue", "-dir", dir, "-name", "tgs-worker", "-out", out)
	if got := tl.must("verify", "-ca", filepath.Join(dir, "ca.crt"), "-cert", filepath.Join(out, "tgs-worker.crt"), "-domain", "production"); !strings.Contains(got, "OK: service tgs-worker") {
		t.Fatalf("verify = %q", got)
	}

	tl.must("server", "issue", "-dir", dir, "-host", "broker.example.org,mqtt.example.org", "-out", out)
	for _, name := range []string{"server.crt", "server.key"} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if code, _, errOut := tl.run("verify", "-ca", filepath.Join(dir, "ca.crt"), "-cert", filepath.Join(out, "server.crt"), "-domain", "production"); code != 1 || errOut == "" {
		t.Fatalf("a server certificate must not pass as a client: code %d, %q", code, errOut)
	}

	if code, _, errOut := tl.run("service", "issue", "-dir", dir, "-name", "worker", "-out", out); code != 1 || !strings.Contains(errOut, "tgs-") {
		t.Fatalf("a bad service name: code %d, %q", code, errOut)
	}
}

func TestNothingIsOverwritten(t *testing.T) {
	tl := newTool(t)
	dir := filepath.Join(t.TempDir(), "ca")
	out := t.TempDir()
	tl.must("ca", "init", "-dir", dir, "-domain", "simulator", "-name", "Sim CA")

	if code, _, errOut := tl.run("ca", "init", "-dir", dir, "-domain", "simulator", "-name", "Another"); code != 1 || !strings.Contains(errOut, "ca.key") {
		t.Fatalf("a second CA in the same directory: code %d, %q", code, errOut)
	}

	tl.must("device", "issue", "-dir", dir, "-device", "ESP32-S3-CLI-000004", "-out", out)
	if code, _, _ := tl.run("device", "issue", "-dir", dir, "-device", "ESP32-S3-CLI-000004", "-out", out); code != 1 {
		t.Fatal("issuing into files that exist must fail instead of overwriting the key of a device")
	}

	if got := tl.must("verify", "-ca", filepath.Join(dir, "ca.crt"), "-cert", filepath.Join(out, "ESP32-S3-CLI-000004.crt"), "-domain", "simulator"); !strings.Contains(got, "simulated-device") {
		t.Fatalf("verify = %q", got)
	}
	if code, _, errOut := tl.run("verify", "-ca", filepath.Join(dir, "ca.crt"), "-cert", filepath.Join(out, "ESP32-S3-CLI-000004.crt"), "-domain", "production"); code != 1 || !strings.Contains(errOut, "domain") {
		t.Fatalf("a simulated device against the production domain: code %d, %q", code, errOut)
	}
}

func TestRevokeNeedsExactlyOneTarget(t *testing.T) {
	tl := newTool(t)
	dir := filepath.Join(t.TempDir(), "ca")
	tl.must("ca", "init", "-dir", dir, "-domain", "production", "-name", "CA")

	for _, args := range [][]string{
		{"revoke", "-dir", dir},
		{"revoke", "-dir", dir, "-serial", "1A", "-device", "ESP32-S3-CLI-000001"},
	} {
		if code, _, errOut := tl.run(args...); code != 2 || !strings.Contains(errOut, "exactly one") {
			t.Errorf("%v: code %d, %q", args, code, errOut)
		}
	}
	if code, _, errOut := tl.run("revoke", "-dir", dir, "-device", "ESP32-S3-CLI-000001"); code != 1 || !strings.Contains(errOut, "no certificate") {
		t.Errorf("a device without certificates: code %d, %q", code, errOut)
	}
	if code, _, errOut := tl.run("revoke", "-dir", dir, "-serial", "1A"); code != 1 || !strings.Contains(errOut, "serial number") {
		t.Errorf("an unknown serial number: code %d, %q", code, errOut)
	}
}

func TestUsageErrors(t *testing.T) {
	tl := newTool(t)
	for _, args := range [][]string{
		{},
		{"nonsense"},
		{"ca"},
		{"ca", "destroy"},
		{"device"},
		{"device", "fly"},
		{"ca", "init"},
		{"ca", "init", "-dir", "x"},
		{"device", "issue", "-dir", "x"},
		{"verify"},
		{"crl"},
		{"ca", "init", "-bogus"},
		{"ca", "init", "-dir", "x", "-domain", "production", "-name", "n", "extra"},
	} {
		if code, _, errOut := tl.run(args...); code != 2 || !strings.Contains(errOut, "usage:") {
			t.Errorf("%v: code %d, stderr %q; want a usage error", args, code, errOut)
		}
	}

	if code, _, errOut := tl.run("ca", "init", "-dir", filepath.Join(t.TempDir(), "x"), "-domain", "staging", "-name", "n"); code != 1 || !strings.Contains(errOut, "domain") {
		t.Errorf("an unknown domain: code %d, %q", code, errOut)
	}
	if code, _, errOut := tl.run("device", "issue", "-dir", filepath.Join(t.TempDir(), "missing"), "-device", "ESP32-S3-CLI-000001"); code != 1 || !strings.Contains(errOut, "cannot read the CA certificate") {
		t.Errorf("a CA directory that does not exist: code %d, %q", code, errOut)
	}
	if code, _, errOut := tl.run("device", "issue", "-dir", "x", "-device", "bad"); code != 1 || !strings.Contains(errOut, "device") {
		t.Errorf("a bad device ID: code %d, %q", code, errOut)
	}
}
