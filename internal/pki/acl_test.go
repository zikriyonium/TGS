package pki

import (
	"os"
	"strings"
	"testing"
)

func readDeployFile(t *testing.T, name string) []string {
	t.Helper()
	raw, err := os.ReadFile("../../deploy/broker/" + name)
	if err != nil {
		t.Fatalf("cannot read deploy/broker/%s: %v", name, err)
	}
	var lines []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestTheACLLimitsADeviceToItsOwnTopics(t *testing.T) {
	lines := readDeployFile(t, "acl.conf")

	// What a device may do, from api/mqtt/telemetry-v1.md and api/mqtt/commands-v1.md.
	want := []string{
		"pattern write tgs/v1/devices/%u/telemetry",
		"pattern write tgs/v1/devices/%u/command-acks",
		"pattern read tgs/v1/devices/%u/commands",
	}
	for _, w := range want {
		found := false
		for _, line := range lines {
			if line == w {
				found = true
			}
		}
		if !found {
			t.Errorf("acl.conf lacks the line %q", w)
		}
	}

	// Before the first "user" line only patterns may appear: everything there
	// applies to every client, so a topic line would open a topic to all.
	for _, line := range lines {
		if strings.HasPrefix(line, "user ") {
			break
		}
		if !strings.HasPrefix(line, "pattern ") {
			t.Errorf("a line before the first user line is not a pattern: %q", line)
		}
		if strings.Contains(line, "+") || strings.Contains(line, "#") {
			t.Errorf("a pattern for every client must not use a wildcard: %q", line)
		}
		if strings.HasPrefix(line, "pattern readwrite") {
			t.Errorf("a device must not get read and write on one topic: %q", line)
		}
	}
}

func TestTheACLGivesTheWorkerWhatItNeeds(t *testing.T) {
	lines := readDeployFile(t, "acl.conf")

	inWorker := false
	got := make(map[string]bool)
	for _, line := range lines {
		if strings.HasPrefix(line, "user ") {
			inWorker = line == "user tgs-worker"
			continue
		}
		if inWorker {
			got[line] = true
		}
	}
	for _, w := range []string{
		"topic read tgs/v1/devices/+/telemetry",
		"topic read tgs/v1/gateways/+/devices/+/telemetry",
		"topic read tgs/v1/devices/+/command-acks",
		"topic write tgs/v1/devices/+/commands",
	} {
		if !got[w] {
			t.Errorf("the tgs-worker section lacks %q", w)
		}
	}
	if len(got) != 4 {
		t.Errorf("the tgs-worker section has %d lines, want exactly the 4 it needs: %v", len(got), got)
	}
}

func TestTheBrokerConfigRequiresClientCertificates(t *testing.T) {
	lines := readDeployFile(t, "mosquitto-mtls.conf")
	set := make(map[string]bool)
	for _, line := range lines {
		set[line] = true
	}

	for _, must := range []string{
		"allow_anonymous false",
		"require_certificate true",
		"use_identity_as_username true",
		"per_listener_settings true",
	} {
		if !set[must] {
			t.Errorf("mosquitto-mtls.conf lacks %q", must)
		}
	}
	for _, key := range []string{"cafile ", "certfile ", "keyfile ", "crlfile ", "acl_file ", "listener "} {
		found := false
		for _, line := range lines {
			if strings.HasPrefix(line, key) {
				found = true
			}
		}
		if !found {
			t.Errorf("mosquitto-mtls.conf lacks a %q line", strings.TrimSpace(key))
		}
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "listener 1883") || strings.HasPrefix(line, "allow_anonymous true") {
			t.Errorf("the mutual TLS broker must not have an open listener: %q", line)
		}
	}
}
