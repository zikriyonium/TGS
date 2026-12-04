package timeseries

import (
	"context"
	"math"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// maxSamplesPerWindow caps how many raw samples one hourly aggregation will
// read. A window with more samples than this is an error rather than a
// silently wrong aggregate.
const maxSamplesPerWindow = 20000

// Aggregator computes hourly and daily aggregates from a Store and writes
// them back. Recomputing a window is safe: the result replaces the previous
// aggregate.
//
// Only samples with a synchronised clock are read from the store, because only
// those can be placed in a window. UnsyncedSamples and RejectedSamples are
// therefore zero in aggregates produced here: samples that fail validation
// are never stored, and unsynchronised ones are not queried.
type Aggregator struct {
	store Store
	clk   clock.Clock
	opts  telemetry.Options
}

// NewAggregator creates an Aggregator. expectedInterval is the nominal time
// between samples; completeAt is the completeness below which an aggregate is
// partial (zero selects the default of 0.95). A nil clk uses the system clock.
func NewAggregator(store Store, clk clock.Clock, expectedInterval time.Duration, completeAt float64) (*Aggregator, error) {
	if store == nil {
		return nil, apperr.New(apperr.KindInvalid, "aggregator_config_invalid", "store must not be nil")
	}
	if expectedInterval <= 0 {
		return nil, apperr.New(apperr.KindInvalid, "aggregator_config_invalid", "expected sample interval must be greater than 0")
	}
	if math.IsNaN(completeAt) || completeAt < 0 || completeAt > 1 {
		return nil, apperr.New(apperr.KindInvalid, "aggregator_config_invalid", "completeness threshold must be between 0 and 1")
	}
	if clk == nil {
		clk = clock.System{}
	}
	return &Aggregator{
		store: store,
		clk:   clk,
		opts:  telemetry.Options{ExpectedInterval: expectedInterval, CompleteAt: completeAt},
	}, nil
}

// AggregateHour computes and stores the aggregate of the IST hour that
// contains t. An hour that has not ended yet is labelled partial.
func (a *Aggregator) AggregateHour(ctx context.Context, device devices.DeviceID, t time.Time) (telemetry.Aggregate, error) {
	start, end := HourWindow(t)

	samples, truncated, err := a.store.SyncedSamples(ctx, device, start, end, maxSamplesPerWindow)
	if err != nil {
		return telemetry.Aggregate{}, err
	}
	if truncated {
		return telemetry.Aggregate{}, apperr.New(apperr.KindInternal, "aggregate_window_too_large",
			"too many samples in one hour to aggregate")
	}

	opts := a.opts
	opts.AsOf = a.clk.Now()
	agg, err := telemetry.AggregateWindow(device, start, end, opts, samples)
	if err != nil {
		return telemetry.Aggregate{}, err
	}
	if err := a.store.PutAggregate(ctx, GranularityHour, agg); err != nil {
		return telemetry.Aggregate{}, err
	}
	return agg, nil
}

// AggregateDay computes and stores the aggregate of the IST day that contains
// t by combining the hourly aggregates already in the store. Hours without an
// aggregate lower the completeness of the day instead of being skipped. Call
// AggregateHour first for hours that received late data.
func (a *Aggregator) AggregateDay(ctx context.Context, device devices.DeviceID, t time.Time) (telemetry.Aggregate, error) {
	start, end := DayWindow(t)

	parts, err := a.store.Aggregates(ctx, device, GranularityHour, start, end)
	if err != nil {
		return telemetry.Aggregate{}, err
	}

	opts := a.opts
	opts.AsOf = a.clk.Now()
	agg, err := telemetry.Combine(device, start, end, opts, parts)
	if err != nil {
		return telemetry.Aggregate{}, err
	}
	if err := a.store.PutAggregate(ctx, GranularityDay, agg); err != nil {
		return telemetry.Aggregate{}, err
	}
	return agg, nil
}
