package loadtest

import (
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/simulation"
)

var testStart = time.Date(2026, 12, 3, 0, 30, 0, 0, time.UTC)

func TestExpectCountsDistinctRecordsPerDevice(t *testing.T) {
	// 10 seconds between samples: the rebooting station of the chaos scenario
	// then has three samples with an unsynchronised clock.
	res, err := simulation.Run(simulation.Chaos(testStart, 8, 10*time.Minute, 10*time.Second, 5))
	if err != nil {
		t.Fatal(err)
	}
	sum := simulation.Summarize(res)
	exp := Expect(res)

	if exp.Messages != len(res.Deliveries) || exp.Messages != sum.Deliveries {
		t.Fatalf("messages = %d, want %d", exp.Messages, len(res.Deliveries))
	}
	if exp.Unique != sum.Unique || exp.Unique >= exp.Messages {
		t.Fatalf("unique = %d (messages %d, simulation says %d); duplicates must add nothing", exp.Unique, exp.Messages, sum.Unique)
	}
	if exp.Unique-exp.Synced != 3 {
		t.Fatalf("records without a synchronised clock = %d, want 3", exp.Unique-exp.Synced)
	}
	if len(exp.Devices) != 8 {
		t.Fatalf("devices = %d, want 8", len(exp.Devices))
	}

	stored, synced := 0, 0
	for id, c := range exp.Devices {
		stored += c.Stored
		synced += c.Synced
		if c.Stored != res.Generated[id] {
			t.Errorf("%s: expected %d records, the station generated %d and every outage ends", id, c.Stored, res.Generated[id])
		}
	}
	if stored != exp.Unique || synced != exp.Synced {
		t.Fatalf("per-device sums = %d/%d, totals = %d/%d", stored, synced, exp.Unique, exp.Synced)
	}
}

func TestExpectOfNothing(t *testing.T) {
	exp := Expect(simulation.Result{})
	if exp.Messages != 0 || exp.Unique != 0 || exp.Synced != 0 || len(exp.Devices) != 0 {
		t.Fatalf("Expect(empty) = %+v", exp)
	}
}

func counts(stored, synced int) DeviceCounts { return DeviceCounts{Stored: stored, Synced: synced} }

func TestCompareStored(t *testing.T) {
	a, b, c := devices.DeviceID("ESP32-S3-SIM-000001"), devices.DeviceID("ESP32-S3-SIM-000002"), devices.DeviceID("ESP32-S3-SIM-000003")

	want := map[devices.DeviceID]DeviceCounts{a: counts(30, 30), b: counts(29, 26)}
	if got := CompareStored(want, map[devices.DeviceID]DeviceCounts{a: counts(30, 30), b: counts(29, 26)}); len(got) != 0 {
		t.Fatalf("identical maps must not differ: %v", got)
	}

	got := map[devices.DeviceID]DeviceCounts{a: counts(30, 30), b: counts(28, 26), c: counts(1, 1)}
	ms := CompareStored(want, got)
	if len(ms) != 2 || ms[0].Device != b || ms[0].Want != 29 || ms[0].Got != 28 || ms[1].Device != c || ms[1].Want != 0 || ms[1].Got != 1 {
		t.Fatalf("mismatches = %v", ms)
	}
	if ms[0].What != "stored records" || !strings.Contains(ms[0].String(), "ESP32-S3-SIM-000002") {
		t.Fatalf("mismatch text = %q", ms[0].String())
	}

	missing := CompareStored(want, map[devices.DeviceID]DeviceCounts{a: counts(30, 30)})
	if len(missing) != 2 || missing[0].Device != b || missing[0].Got != 0 || missing[1].What != "records with a synchronised clock" {
		t.Fatalf("a device that is missing must be reported for both counts: %v", missing)
	}
}

func TestCompareSynced(t *testing.T) {
	a, b := devices.DeviceID("ESP32-S3-SIM-000001"), devices.DeviceID("ESP32-S3-SIM-000002")
	want := map[devices.DeviceID]DeviceCounts{a: counts(30, 30), b: counts(29, 26)}

	if got := CompareSynced(want, map[devices.DeviceID]int{a: 30, b: 26}, "aggregated samples"); len(got) != 0 {
		t.Fatalf("matching sums must not differ: %v", got)
	}
	ms := CompareSynced(want, map[devices.DeviceID]int{a: 30}, "aggregated samples")
	if len(ms) != 1 || ms[0].Device != b || ms[0].Want != 26 || ms[0].Got != 0 || ms[0].What != "aggregated samples" {
		t.Fatalf("mismatches = %v", ms)
	}

	none := map[devices.DeviceID]DeviceCounts{a: counts(5, 0)}
	if got := CompareSynced(none, map[devices.DeviceID]int{}, "x"); len(got) != 0 {
		t.Fatalf("a device with no synchronised records needs no aggregate: %v", got)
	}
}

func TestDescribe(t *testing.T) {
	if Describe(nil, 3) != "" {
		t.Error("no mismatches give an empty text")
	}
	ms := make([]Mismatch, 5)
	for i := range ms {
		ms[i] = Mismatch{Device: "ESP32-S3-SIM-000001", What: "x", Want: i, Got: i + 1}
	}
	text := Describe(ms, 2)
	if strings.Count(text, ";") != 1 || !strings.HasSuffix(text, "(and 3 more)") {
		t.Fatalf("Describe() = %q", text)
	}
	if got := Describe(ms[:2], 5); strings.Contains(got, "more") || strings.Count(got, ";") != 1 {
		t.Fatalf("Describe() of two = %q", got)
	}
	if got := Describe(ms, 0); strings.Count(got, ";") != 0 || !strings.Contains(got, "and 4 more") {
		t.Fatalf("a limit below one shows one mismatch, got %q", got)
	}
}

func TestRate(t *testing.T) {
	if got := Rate(1000, 2*time.Second); got != 500 {
		t.Errorf("Rate(1000, 2s) = %v, want 500", got)
	}
	if got := Rate(5, 0); got != 0 {
		t.Errorf("Rate(5, 0) = %v, want 0", got)
	}
	if got := Rate(5, -time.Second); got != 0 {
		t.Errorf("Rate(5, -1s) = %v, want 0", got)
	}
}

func TestReports(t *testing.T) {
	checks := []Check{
		{Name: "all stored", OK: true, Detail: "30000 of 30000"},
		{Name: "throughput", OK: false, Detail: "50 msg/s | too slow\nsecond line"},
	}
	if !Failed(checks) || Failed(checks[:1]) || Failed(nil) {
		t.Fatal("Failed() is wrong")
	}

	text := Text(checks)
	if !strings.Contains(text, "PASS  all stored - 30000 of 30000\n") || !strings.Contains(text, "FAIL  throughput - ") {
		t.Fatalf("Text() = %q", text)
	}
	if got := Text([]Check{{Name: "bare", OK: true}}); got != "PASS  bare\n" {
		t.Fatalf("a check without detail = %q", got)
	}

	md := Markdown("Load test | 1000", checks)
	if !strings.HasPrefix(md, "## Load test \\| 1000\n") || !strings.Contains(md, "| all stored | ✅ passed | 30000 of 30000 |") {
		t.Fatalf("Markdown() = %q", md)
	}
	if !strings.Contains(md, `❌ failed | 50 msg/s \| too slow second line |`) {
		t.Fatalf("Markdown() must escape bars and newlines: %q", md)
	}
}
