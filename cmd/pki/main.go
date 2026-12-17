// Command pki is the tool of the certificate authority: it creates a CA and
// issues, revokes and checks the certificates of devices, services and the
// broker. A CA is a directory with ca.crt, ca.key (permission 0600),
// ledger.jsonl and crl.number. Run it on a protected machine; see
// docs/device-security.md.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/pki"
)

const usage = `usage:
  pki ca init       -dir DIR -domain production|simulator -name NAME [-days 3650]
  pki device issue  -dir DIR -device ID [-days 730] [-out DIR]
  pki device sign   -dir DIR -device ID -csr FILE [-days 730] -out FILE
  pki service issue -dir DIR -name tgs-NAME [-days 365] [-out DIR]
  pki server issue  -dir DIR -host HOST[,HOST...] [-days 365] [-out DIR]
  pki revoke        -dir DIR (-serial HEX | -device ID | -name NAME) [-reason N]
  pki crl           -dir DIR [-days 7] [-out FILE]
  pki verify        -ca FILE -cert FILE -domain production|simulator [-crl FILE]
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, time.Now))
}

type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

func run(args []string, stdout, stderr io.Writer, now func() time.Time) int {
	err := dispatch(args, stdout, stderr, now())
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.As(err, new(usageError)):
		fmt.Fprintf(stderr, "pki: %v\n\n%s", err, usage)
		return 2
	default:
		fmt.Fprintf(stderr, "pki: %v\n", err)
		return 1
	}
}

func dispatch(args []string, out, errOut io.Writer, now time.Time) error {
	if len(args) == 0 {
		return usageError{"a command is required"}
	}
	rest := args[1:]
	switch args[0] {
	case "ca":
		if len(rest) > 0 && rest[0] == "init" {
			return caInit(rest[1:], out, errOut, now)
		}
	case "device":
		if len(rest) > 0 {
			switch rest[0] {
			case "issue":
				return deviceIssue(rest[1:], out, errOut, now)
			case "sign":
				return deviceSign(rest[1:], out, errOut, now)
			}
		}
	case "service":
		if len(rest) > 0 && rest[0] == "issue" {
			return serviceIssue(rest[1:], out, errOut, now)
		}
	case "server":
		if len(rest) > 0 && rest[0] == "issue" {
			return serverIssue(rest[1:], out, errOut, now)
		}
	case "revoke":
		return revoke(rest, out, errOut, now)
	case "crl":
		return crl(rest, out, errOut, now)
	case "verify":
		return verify(rest, out, errOut, now)
	}
	return usageError{"unknown command " + strings.Join(args[:min(len(args), 2)], " ")}
}

func newFlags(name string, errOut io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(errOut)
	return fs
}

func parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageError{err.Error()}
	}
	if fs.NArg() > 0 {
		return usageError{"unexpected argument " + fs.Arg(0)}
	}
	return nil
}

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

// -------------------------------------------------------------------- files

// writeNew writes a file that must not exist yet, so nothing is overwritten by
// mistake.
func writeNew(path string, data []byte, perm fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return fmt.Errorf("cannot create %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("cannot write %s: %w", path, err)
	}
	return f.Close()
}

// replace writes a file through a temporary file, so a failure never leaves a
// half-written file behind.
func replace(path string, data []byte, perm fs.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return fmt.Errorf("cannot write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("cannot replace %s: %w", path, err)
	}
	return nil
}

func ledgerBytes(l *pki.Ledger) ([]byte, error) {
	var b strings.Builder
	if err := l.Write(&b); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

func loadDir(dir string) (*pki.CA, *pki.Ledger, error) {
	if dir == "" {
		return nil, nil, usageError{"-dir is required"}
	}
	certPEM, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		return nil, nil, fmt.Errorf("cannot read the CA certificate: %w", err)
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, "ca.key"))
	if err != nil {
		return nil, nil, fmt.Errorf("cannot read the CA key: %w", err)
	}
	ca, err := pki.LoadCA(certPEM, keyPEM)
	if err != nil {
		return nil, nil, err
	}

	ledger := pki.NewLedger()
	raw, err := os.ReadFile(filepath.Join(dir, "ledger.jsonl"))
	switch {
	case err == nil:
		if ledger, err = pki.ReadLedger(strings.NewReader(string(raw))); err != nil {
			return nil, nil, err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, nil, fmt.Errorf("cannot read the ledger: %w", err)
	}
	return ca, ledger, nil
}

func saveLedger(dir string, l *pki.Ledger) error {
	data, err := ledgerBytes(l)
	if err != nil {
		return err
	}
	return replace(filepath.Join(dir, "ledger.jsonl"), data, 0o600)
}

func ensureDir(dir string) error {
	if dir == "" {
		dir = "."
	}
	return os.MkdirAll(dir, 0o755)
}

// -------------------------------------------------------------------- commands

func caInit(args []string, out, errOut io.Writer, now time.Time) error {
	fs := newFlags("ca init", errOut)
	dir := fs.String("dir", "", "directory of the new CA (required)")
	domain := fs.String("domain", "", "production or simulator (required)")
	name := fs.String("name", "", "name of the CA (required)")
	validity := fs.Int("days", 3650, "validity in days")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *dir == "" || *domain == "" || *name == "" {
		return usageError{"-dir, -domain and -name are required"}
	}

	ca, err := pki.NewCA(pki.Domain(*domain), *name, days(*validity), now, nil)
	if err != nil {
		return err
	}
	keyPEM, err := ca.KeyPEM()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		return fmt.Errorf("cannot create %s: %w", *dir, err)
	}
	if err := writeNew(filepath.Join(*dir, "ca.key"), keyPEM, 0o600); err != nil {
		return err
	}
	if err := writeNew(filepath.Join(*dir, "ca.crt"), ca.CertPEM(), 0o644); err != nil {
		return err
	}
	if err := writeNew(filepath.Join(*dir, "ledger.jsonl"), nil, 0o600); err != nil {
		return err
	}
	fmt.Fprintf(out, "created the %s CA %q in %s (valid until %s)\nKeep %s safe: whoever has it can issue certificates.\n",
		ca.Domain, *name, *dir, ca.Cert.NotAfter.Format("2006-01-02"), filepath.Join(*dir, "ca.key"))
	return nil
}

func writeIssued(outDir, base string, i pki.Issued) error {
	if err := ensureDir(outDir); err != nil {
		return err
	}
	if err := writeNew(filepath.Join(outDir, base+".crt"), i.CertPEM, 0o644); err != nil {
		return err
	}
	if len(i.KeyPEM) > 0 {
		return writeNew(filepath.Join(outDir, base+".key"), i.KeyPEM, 0o600)
	}
	return nil
}

func deviceIssue(args []string, out, errOut io.Writer, now time.Time) error {
	fs := newFlags("device issue", errOut)
	dir := fs.String("dir", "", "directory of the CA (required)")
	device := fs.String("device", "", "device ID (required)")
	validity := fs.Int("days", int(pki.DefaultDeviceValidity/(24*time.Hour)), "validity in days")
	outDir := fs.String("out", ".", "directory for the certificate and key")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *device == "" {
		return usageError{"-device is required"}
	}
	id, err := devices.ParseDeviceID(*device)
	if err != nil {
		return err
	}
	ca, ledger, err := loadDir(*dir)
	if err != nil {
		return err
	}

	issued, err := ca.IssueDevice(id, days(*validity), now, nil)
	if err != nil {
		return err
	}
	if err := writeIssued(*outDir, *device, issued); err != nil {
		return err
	}
	ledger.RecordIssued(issued, now)
	if err := saveLedger(*dir, ledger); err != nil {
		return err
	}
	fmt.Fprintf(out, "issued %s for %s (serial %s, valid until %s)\n", issued.Kind, *device, issued.Serial, issued.Cert.NotAfter.Format("2006-01-02"))
	return nil
}

func deviceSign(args []string, out, errOut io.Writer, now time.Time) error {
	fs := newFlags("device sign", errOut)
	dir := fs.String("dir", "", "directory of the CA (required)")
	device := fs.String("device", "", "device ID (required)")
	csrFile := fs.String("csr", "", "certificate signing request, PEM (required)")
	validity := fs.Int("days", int(pki.DefaultDeviceValidity/(24*time.Hour)), "validity in days")
	outFile := fs.String("out", "", "file for the certificate (required)")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *device == "" || *csrFile == "" || *outFile == "" {
		return usageError{"-device, -csr and -out are required"}
	}
	id, err := devices.ParseDeviceID(*device)
	if err != nil {
		return err
	}
	csr, err := os.ReadFile(*csrFile)
	if err != nil {
		return fmt.Errorf("cannot read the request: %w", err)
	}
	ca, ledger, err := loadDir(*dir)
	if err != nil {
		return err
	}

	issued, err := ca.SignDeviceCSR(csr, id, days(*validity), now, nil)
	if err != nil {
		return err
	}
	if err := writeNew(*outFile, issued.CertPEM, 0o644); err != nil {
		return err
	}
	ledger.RecordIssued(issued, now)
	if err := saveLedger(*dir, ledger); err != nil {
		return err
	}
	fmt.Fprintf(out, "signed the request for %s (serial %s, valid until %s)\n", *device, issued.Serial, issued.Cert.NotAfter.Format("2006-01-02"))
	return nil
}

func serviceIssue(args []string, out, errOut io.Writer, now time.Time) error {
	fs := newFlags("service issue", errOut)
	dir := fs.String("dir", "", "directory of the CA (required)")
	name := fs.String("name", "", "service name, tgs-... (required)")
	validity := fs.Int("days", int(pki.DefaultServiceValidity/(24*time.Hour)), "validity in days")
	outDir := fs.String("out", ".", "directory for the certificate and key")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *name == "" {
		return usageError{"-name is required"}
	}
	ca, ledger, err := loadDir(*dir)
	if err != nil {
		return err
	}

	issued, err := ca.IssueService(*name, days(*validity), now, nil)
	if err != nil {
		return err
	}
	if err := writeIssued(*outDir, *name, issued); err != nil {
		return err
	}
	ledger.RecordIssued(issued, now)
	if err := saveLedger(*dir, ledger); err != nil {
		return err
	}
	fmt.Fprintf(out, "issued a service certificate for %s (serial %s, valid until %s)\n", *name, issued.Serial, issued.Cert.NotAfter.Format("2006-01-02"))
	return nil
}

func serverIssue(args []string, out, errOut io.Writer, now time.Time) error {
	fs := newFlags("server issue", errOut)
	dir := fs.String("dir", "", "directory of the CA (required)")
	host := fs.String("host", "", "host name, or several separated by commas (required)")
	validity := fs.Int("days", int(pki.DefaultServiceValidity/(24*time.Hour)), "validity in days")
	outDir := fs.String("out", ".", "directory for the certificate and key")
	if err := parse(fs, args); err != nil {
		return err
	}
	if *host == "" {
		return usageError{"-host is required"}
	}
	hosts := strings.Split(*host, ",")
	ca, ledger, err := loadDir(*dir)
	if err != nil {
		return err
	}

	issued, err := ca.IssueServer(hosts, days(*validity), now, nil)
	if err != nil {
		return err
	}
	if err := writeIssued(*outDir, "server", issued); err != nil {
		return err
	}
	ledger.RecordIssued(issued, now)
	if err := saveLedger(*dir, ledger); err != nil {
		return err
	}
	fmt.Fprintf(out, "issued a server certificate for %s (serial %s, valid until %s)\n", strings.Join(hosts, ", "), issued.Serial, issued.Cert.NotAfter.Format("2006-01-02"))
	return nil
}

func revoke(args []string, out, errOut io.Writer, now time.Time) error {
	fs := newFlags("revoke", errOut)
	dir := fs.String("dir", "", "directory of the CA (required)")
	serial := fs.String("serial", "", "serial number (hexadecimal) of one certificate")
	device := fs.String("device", "", "device ID: every certificate of the device that is not revoked yet")
	name := fs.String("name", "", "service name: every certificate of the service that is not revoked yet")
	reason := fs.Int("reason", pki.ReasonUnspecified, "0 unspecified, 1 key compromise, 3 affiliation changed, 4 superseded, 5 cessation of operation")
	if err := parse(fs, args); err != nil {
		return err
	}
	given := 0
	for _, v := range []string{*serial, *device, *name} {
		if v != "" {
			given++
		}
	}
	if given != 1 {
		return usageError{"give exactly one of -serial, -device and -name"}
	}
	_, ledger, err := loadDir(*dir)
	if err != nil {
		return err
	}

	count := 1
	switch {
	case *serial != "":
		err = ledger.Revoke(*serial, *reason, now)
	case *device != "":
		count, err = ledger.RevokeName(*device, *reason, now)
	default:
		count, err = ledger.RevokeName(*name, *reason, now)
	}
	if err != nil {
		return err
	}
	if err := saveLedger(*dir, ledger); err != nil {
		return err
	}
	fmt.Fprintf(out, "revoked %d certificate(s); make a new CRL with `pki crl` and give it to the broker\n", count)
	return nil
}

func crl(args []string, out, errOut io.Writer, now time.Time) error {
	fs := newFlags("crl", errOut)
	dir := fs.String("dir", "", "directory of the CA (required)")
	validity := fs.Int("days", 7, "validity of the CRL in days (1 to 30)")
	outFile := fs.String("out", "", "file for the CRL (default: crl.pem in the CA directory)")
	if err := parse(fs, args); err != nil {
		return err
	}
	ca, ledger, err := loadDir(*dir)
	if err != nil {
		return err
	}

	numberFile := filepath.Join(*dir, "crl.number")
	var number int64
	if raw, err := os.ReadFile(numberFile); err == nil {
		if number, err = strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err != nil || number < 0 {
			return fmt.Errorf("%s does not hold a number", numberFile)
		}
	} else if !errors.Is(err, fs2NotExist) {
		return fmt.Errorf("cannot read %s: %w", numberFile, err)
	}
	number++

	revoked := ledger.RevocationsAt(now)
	data, err := ca.CreateCRL(revoked, number, now, days(*validity), nil)
	if err != nil {
		return err
	}
	target := *outFile
	if target == "" {
		target = filepath.Join(*dir, "crl.pem")
	}
	if err := replace(target, data, 0o644); err != nil {
		return err
	}
	if err := replace(numberFile, []byte(strconv.FormatInt(number, 10)+"\n"), 0o600); err != nil {
		return err
	}
	fmt.Fprintf(out, "wrote CRL number %d with %d revoked certificate(s) to %s, valid until %s\nReload the broker to use it.\n",
		number, len(revoked), target, now.Add(days(*validity)).Format("2006-01-02 15:04"))
	return nil
}

var fs2NotExist = fs.ErrNotExist

func verify(args []string, out, errOut io.Writer, now time.Time) error {
	flags := newFlags("verify", errOut)
	caFile := flags.String("ca", "", "CA certificate (required)")
	certFile := flags.String("cert", "", "certificate to check (required)")
	domain := flags.String("domain", "", "production or simulator (required)")
	crlFile := flags.String("crl", "", "CRL; without it revocation is not checked")
	if err := parse(flags, args); err != nil {
		return err
	}
	if *caFile == "" || *certFile == "" || *domain == "" {
		return usageError{"-ca, -cert and -domain are required"}
	}

	caPEM, err := os.ReadFile(*caFile)
	if err != nil {
		return fmt.Errorf("cannot read the CA certificate: %w", err)
	}
	ca, err := pki.ParseCertificatePEM(caPEM)
	if err != nil {
		return err
	}
	certPEM, err := os.ReadFile(*certFile)
	if err != nil {
		return fmt.Errorf("cannot read the certificate: %w", err)
	}
	cert, err := pki.ParseCertificatePEM(certPEM)
	if err != nil {
		return err
	}

	opt := pki.VerifyOptions{CA: ca, Domain: pki.Domain(*domain), Now: now}
	if *crlFile != "" {
		raw, err := os.ReadFile(*crlFile)
		if err != nil {
			return fmt.Errorf("cannot read the CRL: %w", err)
		}
		if opt.CRL, err = pki.ParseCRL(raw); err != nil {
			return err
		}
		opt.RequireCRL = true
	}

	id, err := pki.VerifyClient(cert, opt)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "OK: %s %s (serial %s)\n", id.Kind, id.Name, pki.SerialHex(cert.SerialNumber))
	return nil
}
