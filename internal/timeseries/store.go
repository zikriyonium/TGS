package timeseries

import (
	"context"
	"math"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// DefaultRawWindowDays is how many days of raw telemetry the cloud keeps by
// default (D-002).
const DefaultRawWindowDays = 14

// MaxRawWindowDays is the largest raw window that may be configured without a
// new ADR.
const MaxRawWindowDays = 90

// Granularity is the length of an aggregate window.
type Granularity string

// Aggregate granularities.
const GranularityHour Granularity = "hour"

// GranularityDay is the IST calendar day.
const GranularityDay Granularity = "day"

// Valid reports whether g is a known granularity.
func (g Granularity) Valid() bool {
	return g == GranularityHour || g == GranularityDay
}

// Store is the storage contract for raw telemetry and aggregates. A native
// PostgreSQL implementation follows; MemoryStore serves tests and the
// simulator.
//
// Error contract (apperr kinds): KindInvalid for malformed input and
// KindUnavailable when the backing store cannot be reached. Implementations
// must be safe for concurrent use and honour context cancellation.
type Store interface {
	// InsertSample stores s unless a sample with the same RecordKey is
	// already stored. It reports whether s was stored. Duplicates are not an
	// error: redelivery is normal.
	InsertSample(ctx context.Context, s telemetry.Sample) (inserted bool, err error)

	// SyncedSamples returns the samples of device with a synchronised clock
	// whose device time is in [from, to), oldest first, at most limit of
	// them. truncated is true when more samples matched than limit allowed,
	// in which case the result must not be used to compute an aggregate.
	SyncedSamples(ctx context.Context, device devices.DeviceID, from, to time.Time, limit int) (samples []telemetry.Sample, truncated bool, err error)

	// PutAggregate stores a, replacing an earlier aggregate of the same
	// device, granularity and window start. Recomputing after late data
	// arrives therefore just overwrites.
	PutAggregate(ctx context.Context, g Granularity, a telemetry.Aggregate) error

	// Aggregates returns the aggregates of device and granularity whose
	// window starts in [from, to), oldest first.
	Aggregates(ctx context.Context, device devices.DeviceID, g Granularity, from, to time.Time) ([]telemetry.Aggregate, error)

	// PurgeSamplesBefore deletes raw samples received before cutoff and
	// returns how many were deleted. Aggregates are never purged here.
	PurgeSamplesBefore(ctx context.Context, cutoff time.Time) (int, error)
}

// ValidateRawWindowDays reports whether n is an allowed raw window.
func ValidateRawWindowDays(n int) error {
	if n < 1 || n > MaxRawWindowDays {
		return apperr.New(apperr.KindInvalid, "raw_window_invalid", "raw window must be between 1 and 90 days")
	}
	return nil
}

// RawCutoff returns the time before which raw samples are purged: the start
// of the UTC day windowDays days before now. Cutting on whole UTC days matches
// the daily database partitions, so a purge drops whole partitions.
func RawCutoff(now time.Time, windowDays int) time.Time {
	u := now.UTC()
	day := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	return day.AddDate(0, 0, -windowDays)
}

// ValidateSampleForStorage checks everything a Store requires of a sample on
// top of Sample.Validate: the sequence number must fit a signed 64-bit
// database column.
func ValidateSampleForStorage(s telemetry.Sample) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if s.Key.Seq > math.MaxInt64 {
		return apperr.New(apperr.KindInvalid, "sample_seq_out_of_range", "sequence number is too large to store")
	}
	return nil
}

// ValidateAggregate checks that a is well formed for granularity g. It mirrors
// the database constraints.
func ValidateAggregate(g Granularity, a telemetry.Aggregate) error {
	if !g.Valid() {
		return apperr.New(apperr.KindInvalid, "granularity_invalid", "granularity must be hour or day")
	}
	if err := a.Device.Validate(); err != nil {
		return err
	}

	aligned := false
	switch g {
	case GranularityHour:
		aligned = IsHourWindow(a.Start, a.End)
	case GranularityDay:
		aligned = IsDayWindow(a.Start, a.End)
	}
	if !aligned {
		return apperr.New(apperr.KindInvalid, "aggregate_window_misaligned", "aggregate window is not aligned to IST for its granularity")
	}

	if a.SampleCount < 0 || a.UnsyncedSamples < 0 || a.RejectedSamples < 0 || a.ExpectedCount < 1 {
		return apperr.New(apperr.KindInvalid, "aggregate_counts_invalid", "aggregate counts are out of range")
	}
	if !finite(a.Completeness) || a.Completeness < 0 || a.Completeness > 1 {
		return apperr.New(apperr.KindInvalid, "aggregate_completeness_invalid", "completeness must be between 0 and 1")
	}
	if !finite(a.RainTotalMM) || a.RainTotalMM < 0 {
		return apperr.New(apperr.KindInvalid, "aggregate_rain_invalid", "rain total must be zero or more")
	}
	for m, st := range a.Metrics {
		if !telemetry.Known(m) || st.Count < 1 || !finite(st.Min) || !finite(st.Max) || !finite(st.Mean) || st.Min > st.Max {
			return apperr.New(apperr.KindInvalid, "aggregate_metrics_invalid", "aggregate metric statistics are invalid")
		}
	}
	return nil
}

func finite(f float64) bool {
	return !math.IsNaN(f) && !math.IsInf(f, 0)
}
