package telemetry

import (
	"maps"
	"math"
	"slices"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

const defaultCompleteAt = 0.95

// Options configures aggregation.
type Options struct {
	// ExpectedInterval is the nominal time between samples. The expected
	// sample count of a window is its length divided by this interval.
	ExpectedInterval time.Duration

	// CompleteAt is the completeness ratio below which an aggregate is
	// labelled partial. Zero selects 0.95, the station-day completeness
	// target of the original document (an ASSUMPTION for hourly windows).
	CompleteAt float64

	// AsOf is the time at which the aggregate is computed. A window that has
	// not ended by AsOf is labelled partial. The zero value means "the window
	// is closed".
	AsOf time.Time
}

func (o Options) normalize() (Options, error) {
	if o.ExpectedInterval <= 0 {
		return o, aggregateInvalid("aggregate_options_invalid", "expected sample interval must be greater than 0")
	}
	if o.CompleteAt == 0 {
		o.CompleteAt = defaultCompleteAt
	}
	if math.IsNaN(o.CompleteAt) || o.CompleteAt < 0 || o.CompleteAt > 1 {
		return o, aggregateInvalid("aggregate_options_invalid", "completeness threshold must be between 0 and 1")
	}
	return o, nil
}

// MetricStats summarises one metric over a window.
type MetricStats struct {
	Count int
	Min   float64
	Max   float64
	Mean  float64
}

// Aggregate is the hourly or daily summary of one device (original document,
// sections 8.4 and 8.5). Completeness and the partial label are always
// present so a partial period is never shown as complete.
type Aggregate struct {
	// Device is the device the aggregate belongs to.
	Device devices.DeviceID

	// Start and End delimit the window [Start, End), in UTC.
	Start time.Time

	End time.Time

	// SampleCount is the number of distinct, valid, clock-synchronised
	// samples inside the window.
	SampleCount int

	// ExpectedCount is the number of samples expected at the nominal cadence.
	ExpectedCount int

	// Completeness is SampleCount divided by ExpectedCount, at most 1.
	Completeness float64

	// Partial is true when the window is still open, completeness is below
	// the threshold, or (for a combined aggregate) any part was partial.
	Partial bool

	// UnsyncedSamples counts samples left out because their device clock was
	// not synchronised, so their timestamps cannot place them in a window.
	UnsyncedSamples int

	// RejectedSamples counts samples that failed validation.
	RejectedSamples int

	// Simulated is true when the aggregate is made of simulated samples.
	Simulated bool

	// CalibrationVersions lists the distinct calibration versions seen, in
	// ascending order, so a later correction can be traced.
	CalibrationVersions []uint32

	// Metrics holds per-metric statistics for the metrics that had values.
	Metrics map[Metric]MetricStats

	// RainTotalMM is the sum of rain over the window.
	RainTotalMM float64
}

type accumulator struct {
	count int
	min   float64
	max   float64
	sum   float64
}

func (a *accumulator) add(v float64) {
	a.addStats(MetricStats{Count: 1, Min: v, Max: v, Mean: v})
}

// addStats merges st into the accumulator. The sum is rebuilt from the mean
// weighted by the count.
func (a *accumulator) addStats(st MetricStats) {
	if a.count == 0 {
		a.min, a.max = st.Min, st.Max
	} else {
		a.min = math.Min(a.min, st.Min)
		a.max = math.Max(a.max, st.Max)
	}
	a.count += st.Count
	a.sum += st.Mean * float64(st.Count)
}

func statsFrom(acc map[Metric]*accumulator) map[Metric]MetricStats {
	out := make(map[Metric]MetricStats, len(acc))
	for m, a := range acc {
		out[m] = MetricStats{Count: a.count, Min: a.min, Max: a.max, Mean: a.sum / float64(a.count)}
	}
	return out
}

// AggregateWindow summarises the samples of one device that fall inside
// [start, end).
//
// Rules:
//   - Samples with the same RecordKey are counted once (the first wins), so
//     redelivery is harmless.
//   - Samples that fail Sample.Validate are counted in RejectedSamples.
//   - Samples from an unsynchronised clock are left out and counted in
//     UnsyncedSamples.
//   - Samples outside the window are ignored.
//   - Samples of another device are an error, and so is mixing simulated and
//     real samples.
func AggregateWindow(device devices.DeviceID, start, end time.Time, opts Options, samples []Sample) (Aggregate, error) {
	opts, err := opts.normalize()
	if err != nil {
		return Aggregate{}, err
	}
	if err := device.Validate(); err != nil {
		return Aggregate{}, err
	}
	expected, err := expectedCount(start, end, opts)
	if err != nil {
		return Aggregate{}, err
	}

	agg := Aggregate{
		Device:        device,
		Start:         start.UTC(),
		End:           end.UTC(),
		ExpectedCount: expected,
	}
	acc := make(map[Metric]*accumulator)
	versions := make(map[uint32]struct{})
	seen := make(map[RecordKey]struct{}, len(samples))
	var sawSimulated, sawReal bool

	for _, s := range samples {
		if s.Key.Device != device {
			return Aggregate{}, aggregateInvalid("aggregate_device_mismatch", "sample belongs to a different device")
		}
		if _, dup := seen[s.Key]; dup {
			continue
		}
		seen[s.Key] = struct{}{}

		if s.Validate() != nil {
			agg.RejectedSamples++
			continue
		}
		if !s.ClockSynced {
			agg.UnsyncedSamples++
			continue
		}
		if s.DeviceTime.Before(start) || !s.DeviceTime.Before(end) {
			continue
		}

		agg.SampleCount++
		versions[s.CalibrationVersion] = struct{}{}
		if s.Simulated {
			sawSimulated = true
		} else {
			sawReal = true
		}
		for m, v := range s.Values {
			a := acc[m]
			if a == nil {
				a = &accumulator{}
				acc[m] = a
			}
			a.add(v)
		}
	}

	if sawSimulated && sawReal {
		return Aggregate{}, aggregateInvalid("aggregate_mixed_simulated", "simulated and real samples cannot be aggregated together")
	}

	agg.Simulated = sawSimulated
	agg.CalibrationVersions = slices.Sorted(maps.Keys(versions))
	agg.Metrics = statsFrom(acc)
	if a, ok := acc[MetricRainMM]; ok {
		agg.RainTotalMM = a.sum
	}
	finish(&agg, opts, false)
	return agg, nil
}

// Combine merges aggregates of one device into a longer window, for example
// 24 hourly aggregates into a daily one. The parts must lie inside
// [start, end) and must not overlap; hours that have no aggregate lower the
// completeness of the result instead of being skipped.
//
// Minimum and maximum are exact. The mean is weighted by sample count.
func Combine(device devices.DeviceID, start, end time.Time, opts Options, parts []Aggregate) (Aggregate, error) {
	opts, err := opts.normalize()
	if err != nil {
		return Aggregate{}, err
	}
	if err := device.Validate(); err != nil {
		return Aggregate{}, err
	}
	expected, err := expectedCount(start, end, opts)
	if err != nil {
		return Aggregate{}, err
	}

	sorted := slices.Clone(parts)
	slices.SortFunc(sorted, func(a, b Aggregate) int { return a.Start.Compare(b.Start) })

	out := Aggregate{
		Device:        device,
		Start:         start.UTC(),
		End:           end.UTC(),
		ExpectedCount: expected,
	}
	acc := make(map[Metric]*accumulator)
	versions := make(map[uint32]struct{})
	var sawSimulated, sawReal, anyPartial bool

	for i, p := range sorted {
		if p.Device != device {
			return Aggregate{}, aggregateInvalid("aggregate_device_mismatch", "part belongs to a different device")
		}
		if !p.End.After(p.Start) || p.Start.Before(start) || p.End.After(end) {
			return Aggregate{}, aggregateInvalid("aggregate_part_outside_period", "part lies outside the combined period")
		}
		if i > 0 && p.Start.Before(sorted[i-1].End) {
			return Aggregate{}, aggregateInvalid("aggregate_parts_overlap", "parts must not overlap")
		}

		out.SampleCount += p.SampleCount
		out.UnsyncedSamples += p.UnsyncedSamples
		out.RejectedSamples += p.RejectedSamples
		out.RainTotalMM += p.RainTotalMM
		anyPartial = anyPartial || p.Partial

		if p.SampleCount > 0 {
			if p.Simulated {
				sawSimulated = true
			} else {
				sawReal = true
			}
		}
		for _, v := range p.CalibrationVersions {
			versions[v] = struct{}{}
		}
		for m, st := range p.Metrics {
			if st.Count == 0 {
				continue
			}
			a := acc[m]
			if a == nil {
				a = &accumulator{}
				acc[m] = a
			}
			a.addStats(st)
		}
	}

	if sawSimulated && sawReal {
		return Aggregate{}, aggregateInvalid("aggregate_mixed_simulated", "simulated and real aggregates cannot be combined")
	}

	out.Simulated = sawSimulated
	out.CalibrationVersions = slices.Sorted(maps.Keys(versions))
	out.Metrics = statsFrom(acc)
	finish(&out, opts, anyPartial)
	return out, nil
}

func finish(a *Aggregate, opts Options, forcePartial bool) {
	a.Completeness = math.Min(1, float64(a.SampleCount)/float64(a.ExpectedCount))
	open := !opts.AsOf.IsZero() && opts.AsOf.Before(a.End)
	a.Partial = forcePartial || open || a.Completeness < opts.CompleteAt
}

func expectedCount(start, end time.Time, opts Options) (int, error) {
	if !end.After(start) {
		return 0, aggregateInvalid("aggregate_window_invalid", "window must end after it starts")
	}
	n := int(end.Sub(start) / opts.ExpectedInterval)
	if n < 1 {
		return 0, aggregateInvalid("aggregate_window_invalid", "window is shorter than the expected sample interval")
	}
	return n, nil
}

func aggregateInvalid(code, msg string) error {
	return apperr.New(apperr.KindInvalid, code, msg)
}
