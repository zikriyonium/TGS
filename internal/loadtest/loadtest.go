// Package loadtest holds the checks of the scale test: what a simulated fleet
// should have produced, how to compare that with what the database holds, and
// how to word the report. It does not touch the network or the database, so
// it can be tested on its own; cmd/loadtest does the publishing and the
// queries.
package loadtest

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/simulation"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// DeviceCounts is what one device should have in the database.
type DeviceCounts struct {
	// Stored is the number of distinct records of the device.
	Stored int

	// Synced is how many of them were written with a synchronised clock. Only
	// those are counted in the aggregates.
	Synced int
}

// Expectation is what a simulation run should leave in the database.
type Expectation struct {
	// Messages is the number of messages published, duplicates included.
	Messages int

	// Unique is the number of distinct records.
	Unique int

	// Synced is how many of them have a synchronised clock.
	Synced int

	// Devices holds the counts per device.
	Devices map[devices.DeviceID]DeviceCounts
}

// Expect works out what the database must hold after every delivery of res was
// published and processed. A duplicate adds nothing.
func Expect(res simulation.Result) Expectation {
	exp := Expectation{Messages: len(res.Deliveries), Devices: make(map[devices.DeviceID]DeviceCounts)}
	seen := make(map[telemetry.RecordKey]struct{}, len(res.Deliveries))

	for _, d := range res.Deliveries {
		key := d.Sample.Key
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}

		c := exp.Devices[key.Device]
		c.Stored++
		exp.Unique++
		if d.Sample.ClockSynced {
			c.Synced++
			exp.Synced++
		}
		exp.Devices[key.Device] = c
	}
	return exp
}

// Mismatch is one difference between what was expected and what was found.
type Mismatch struct {
	Device devices.DeviceID
	What   string
	Want   int
	Got    int
}

// String describes the mismatch.
func (m Mismatch) String() string {
	return fmt.Sprintf("%s: %s is %d, expected %d", m.Device, m.What, m.Got, m.Want)
}

func sortedIDs[V any, W any](a map[devices.DeviceID]V, b map[devices.DeviceID]W) []devices.DeviceID {
	seen := make(map[devices.DeviceID]struct{}, len(a)+len(b))
	var ids []devices.DeviceID
	for id := range a {
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for id := range b {
		if _, ok := seen[id]; !ok {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// CompareStored compares the records found per device with the expected ones.
// A device that is missing, or that is not expected, shows up as a mismatch.
func CompareStored(want, got map[devices.DeviceID]DeviceCounts) []Mismatch {
	var out []Mismatch
	for _, id := range sortedIDs(want, got) {
		w, g := want[id], got[id]
		if w.Stored != g.Stored {
			out = append(out, Mismatch{Device: id, What: "stored records", Want: w.Stored, Got: g.Stored})
		}
		if w.Synced != g.Synced {
			out = append(out, Mismatch{Device: id, What: "records with a synchronised clock", Want: w.Synced, Got: g.Synced})
		}
	}
	return out
}

// CompareSynced compares a count per device (for example the sum of the sample
// counts of its hourly aggregates) with the number of synchronised records
// that were expected.
func CompareSynced(want map[devices.DeviceID]DeviceCounts, got map[devices.DeviceID]int, what string) []Mismatch {
	var out []Mismatch
	for _, id := range sortedIDs(want, got) {
		if w, g := want[id].Synced, got[id]; w != g {
			out = append(out, Mismatch{Device: id, What: what, Want: w, Got: g})
		}
	}
	return out
}

// Describe lists the first limit mismatches in one line.
func Describe(ms []Mismatch, limit int) string {
	if len(ms) == 0 {
		return ""
	}
	if limit < 1 {
		limit = 1
	}
	shown := ms
	if len(shown) > limit {
		shown = shown[:limit]
	}
	parts := make([]string, 0, len(shown))
	for _, m := range shown {
		parts = append(parts, m.String())
	}
	text := strings.Join(parts, "; ")
	if rest := len(ms) - len(shown); rest > 0 {
		text += fmt.Sprintf(" (and %d more)", rest)
	}
	return text
}

// Rate is the number of items per second. It is 0 when no time has passed.
func Rate(items int, elapsed time.Duration) float64 {
	if elapsed <= 0 {
		return 0
	}
	return float64(items) / elapsed.Seconds()
}

// Check is the result of one check of the scale test.
type Check struct {
	Name   string
	OK     bool
	Detail string
}

// Failed reports whether any check failed.
func Failed(checks []Check) bool {
	for _, c := range checks {
		if !c.OK {
			return true
		}
	}
	return false
}

// Text writes the checks as plain lines for a log.
func Text(checks []Check) string {
	var b strings.Builder
	for _, c := range checks {
		status := "PASS"
		if !c.OK {
			status = "FAIL"
		}
		fmt.Fprintf(&b, "%s  %s", status, c.Name)
		if c.Detail != "" {
			fmt.Fprintf(&b, " - %s", c.Detail)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func cell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	return strings.ReplaceAll(s, "\n", " ")
}

// Markdown writes the checks as a table for the summary page of a workflow run.
func Markdown(title string, checks []Check) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## %s\n\n| Check | Result | Detail |\n|---|---|---|\n", cell(title))
	for _, c := range checks {
		result := "✅ passed"
		if !c.OK {
			result = "❌ failed"
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", cell(c.Name), result, cell(c.Detail))
	}
	return b.String()
}
