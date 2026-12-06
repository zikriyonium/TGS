package simulation

import (
	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// Summary counts what a simulation run produced.
type Summary struct {
	// Deliveries is the number of arriving messages, duplicates included.
	Deliveries int

	// Unique is the number of distinct records among them.
	Unique int

	// Duplicates counts the second copies.
	Duplicates int

	// Buffered counts messages sent from a station's backlog after an outage.
	Buffered int

	// OutOfOrder counts messages whose record is older than one that already
	// arrived from the same device.
	OutOfOrder int

	// Unsynced counts messages written before the device clock was synchronised.
	Unsynced int

	// Faulted counts messages that report at least one sensor fault.
	Faulted int

	// Undelivered counts records stuck in a backlog at the end.
	Undelivered int
}

// Summarize counts the features of a result.
func Summarize(res Result) Summary {
	s := Summary{Deliveries: len(res.Deliveries), Undelivered: res.Undelivered}
	newest := make(map[devices.DeviceID]telemetry.RecordKey)
	seen := make(map[telemetry.RecordKey]struct{})

	for _, d := range res.Deliveries {
		key := d.Sample.Key
		if d.Duplicate {
			s.Duplicates++
		}
		if d.Buffered {
			s.Buffered++
		}
		if !d.Sample.ClockSynced {
			s.Unsynced++
		}
		if len(d.Sample.Faulted) > 0 {
			s.Faulted++
		}
		if _, dup := seen[key]; !dup {
			seen[key] = struct{}{}
			s.Unique++
		}

		prev, ok := newest[key.Device]
		if !ok {
			newest[key.Device] = key
			continue
		}
		if c, _ := key.Compare(prev); c < 0 {
			s.OutOfOrder++
		} else if c > 0 {
			newest[key.Device] = key
		}
	}
	return s
}
