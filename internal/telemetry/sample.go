package telemetry

import (
	"maps"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

// maxFutureSkew is how far a synchronised device timestamp may be ahead of
// the time the backend received it before the sample is rejected. PROPOSED.
const maxFutureSkew = 5 * time.Minute

// Sample is one measurement record from one device (original document,
// section 8.5): it carries a device timestamp, a monotonic key, the
// calibration version applied, and one value per working sensor.
//
// A metric that is absent from Values has no value. A sensor fault is
// recorded in Faulted instead of substituting a value (document, section
// 13.1).
type Sample struct {
	// Key identifies the record: device, boot counter and sequence.
	Key RecordKey

	// DeviceTime is the timestamp written by the device. It is only
	// trustworthy when ClockSynced is true.
	DeviceTime time.Time

	// ReceivedAt is when the backend received the record.
	ReceivedAt time.Time

	// ClockSynced is false for records written before the device clock was
	// synchronised after a reboot (document, section 13.1).
	ClockSynced bool

	// CalibrationVersion is the calibration version applied to the values.
	// Which number the firmware starts counting from is part of the firmware
	// contract, so zero is accepted.
	CalibrationVersion uint32

	// Simulated marks data produced by the simulator. It is carried through
	// storage and aggregation so simulated data is never mixed with real data.
	Simulated bool

	// Values holds the measured and derived values by metric.
	Values map[Metric]float64

	// Faulted lists metrics whose sensor reported a fault.
	Faulted map[Metric]bool
}

// Validate reports whether the sample is well formed. It does not decide
// whether the sample is a duplicate or out of order; see LatestStore.
func (s Sample) Validate() error {
	if err := s.Key.Validate(); err != nil {
		return err
	}
	if s.DeviceTime.IsZero() {
		return invalidSample("sample_time_invalid", "sample has no device timestamp")
	}
	if s.ReceivedAt.IsZero() {
		return invalidSample("sample_time_invalid", "sample has no receive timestamp")
	}
	if s.ClockSynced && s.DeviceTime.After(s.ReceivedAt.Add(maxFutureSkew)) {
		return invalidSample("sample_time_in_future", "device timestamp is too far in the future")
	}

	faults := 0
	for m, faulted := range s.Faulted {
		if !Known(m) {
			return invalidSample("metric_unknown", "sample reports a fault for an unknown metric")
		}
		if !faulted {
			continue
		}
		faults++
		if _, has := s.Values[m]; has {
			return invalidSample("sample_fault_conflict", "a metric cannot have both a value and a fault")
		}
	}
	for m, v := range s.Values {
		if err := ValidateValue(m, v); err != nil {
			return err
		}
	}
	if len(s.Values)+faults == 0 {
		return invalidSample("sample_empty", "sample has neither values nor faults")
	}
	return nil
}

// Clone returns a copy that shares no maps with s.
func (s Sample) Clone() Sample {
	c := s
	c.Values = maps.Clone(s.Values)
	c.Faulted = maps.Clone(s.Faulted)
	return c
}

func invalidSample(code, msg string) error {
	return apperr.New(apperr.KindInvalid, code, msg)
}
