package alerts

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/zikriyonium/TGS/internal/devices"
	"github.com/zikriyonium/TGS/internal/jobs"
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/platform/clock"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// DefaultMaxSampleAge is how old a reading may be and still be looked at.
const DefaultMaxSampleAge = 5 * time.Minute

// StationLookup tells which station a device served at some time.
// stations.Repository satisfies it.
type StationLookup interface {
	StationForDevice(ctx context.Context, device devices.DeviceID, when time.Time) (stations.StationID, error)
}

// Source gives the engine the newest reading of every device that reported
// recently.
type Source interface {
	LatestSamplesSince(ctx context.Context, receivedSince time.Time) ([]telemetry.Sample, error)
}

// Config configures an Engine.
type Config struct {
	// Store keeps the alerts. Required.
	Store Store

	// Stations maps devices to stations. Required.
	Stations StationLookup

	// Rules are the rules to apply. Nil selects DefaultRules.
	Rules []Rule

	// Clock supplies the current time. Nil uses the system clock.
	Clock clock.Clock

	// MaxSampleAge is how old a reading may be. Zero selects 5 minutes.
	MaxSampleAge time.Duration

	// Logger receives messages about alerts. Nil uses slog.Default().
	Logger *slog.Logger
}

// Result counts what one evaluation did.
type Result struct {
	Samples     int
	Skipped     int
	Raised      int
	Escalated   int
	Deescalated int
	Updated     int
	Cleared     int
	Failures    int
}

// Engine compares readings with rules and keeps the alerts up to date.
//
// A reading is ignored when it is too old, when its device is not bound to a
// station, when the metric is missing or when the sensor is marked faulted:
// a faulted sensor's value says nothing. Evaluating the same reading again
// changes nothing, so the engine can run as often as it likes. Only one
// instance may evaluate at a time (the job runner's lock takes care of that).
type Engine struct {
	cfg   Config
	rules []Rule
}

// NewEngine creates an Engine.
func NewEngine(cfg Config) (*Engine, error) {
	if cfg.Store == nil || cfg.Stations == nil {
		return nil, apperr.New(apperr.KindInvalid, "alerts_config_invalid", "a store and a station lookup are required")
	}
	if cfg.MaxSampleAge < 0 {
		return nil, apperr.New(apperr.KindInvalid, "alerts_config_invalid", "the maximum reading age must not be negative")
	}
	if cfg.MaxSampleAge == 0 {
		cfg.MaxSampleAge = DefaultMaxSampleAge
	}
	if cfg.Clock == nil {
		cfg.Clock = clock.System{}
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	rules := cfg.Rules
	if rules == nil {
		rules = DefaultRules()
	}
	if err := ValidateRules(rules); err != nil {
		return nil, err
	}
	return &Engine{cfg: cfg, rules: rules}, nil
}

// Evaluate applies the rules to the readings. It keeps going when one
// evaluation fails and returns an error at the end if any did.
func (e *Engine) Evaluate(ctx context.Context, samples []telemetry.Sample) (Result, error) {
	var res Result
	var firstErr error
	now := e.cfg.Clock.Now().UTC()
	fail := func(err error) {
		res.Failures++
		if firstErr == nil {
			firstErr = err
		}
	}

	for _, s := range samples {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		res.Samples++

		if now.Sub(s.ReceivedAt) > e.cfg.MaxSampleAge {
			res.Skipped++
			continue
		}
		station, err := e.cfg.Stations.StationForDevice(ctx, s.Key.Device, s.ReceivedAt)
		if err != nil {
			if apperr.KindOf(err) == apperr.KindNotFound {
				res.Skipped++
				continue
			}
			fail(err)
			continue
		}

		for _, rule := range e.rules {
			value, ok := s.Values[rule.Metric]
			if !ok || s.Faulted[rule.Metric] || math.IsNaN(value) || math.IsInf(value, 0) {
				continue
			}
			if err := e.apply(ctx, now, station, s, rule, value, &res); err != nil {
				fail(err)
			}
		}
	}

	if firstErr != nil {
		return res, apperr.Wrap(apperr.KindUnavailable, "alerts_incomplete",
			fmt.Sprintf("%d alert evaluations failed", res.Failures), firstErr)
	}
	return res, nil
}

func (e *Engine) apply(ctx context.Context, now time.Time, station stations.StationID, s telemetry.Sample, rule Rule, value float64, res *Result) error {
	store := e.cfg.Store
	open, found, err := store.FindOpen(ctx, station, rule.Metric, rule.Direction)
	if err != nil {
		return err
	}

	var current Severity
	if found {
		current = open.Severity
	}
	level, active := rule.Evaluate(value, current)

	switch {
	case !found && !active:
		return nil

	case !found:
		_, err := store.Raise(ctx, NewAlert{
			Station:   station,
			Device:    s.Key.Device,
			Metric:    rule.Metric,
			Direction: rule.Direction,
			Severity:  level.Severity,
			Value:     value,
			Limit:     level.Limit,
			Simulated: s.Simulated,
			At:        now,
		})
		if err != nil {
			return err
		}
		res.Raised++
		e.log(ctx, "raised", station, rule, level.Severity, value, s.Simulated)

	case !active:
		if _, err := store.Clear(ctx, open.ID, value, now); err != nil {
			return err
		}
		res.Cleared++
		e.log(ctx, "cleared", station, rule, open.Severity, value, s.Simulated)

	default:
		if level.Severity == open.Severity && level.Limit == open.Limit && value == open.Value {
			return nil
		}
		if _, err := store.Update(ctx, open.ID, level.Severity, level.Limit, value, now); err != nil {
			return err
		}
		switch {
		case level.Severity.Rank() > open.Severity.Rank():
			res.Escalated++
			e.log(ctx, "escalated", station, rule, level.Severity, value, s.Simulated)
		case level.Severity.Rank() < open.Severity.Rank():
			res.Deescalated++
			e.log(ctx, "deescalated", station, rule, level.Severity, value, s.Simulated)
		default:
			res.Updated++
		}
	}
	return nil
}

func (e *Engine) log(ctx context.Context, event string, station stations.StationID, rule Rule, severity Severity, value float64, simulated bool) {
	e.cfg.Logger.InfoContext(ctx, "alert",
		"event", event,
		"station", station.String(),
		"metric", string(rule.Metric),
		"direction", string(rule.Direction),
		"severity", string(severity),
		"value", value,
		"simulated", simulated,
	)
}

// Run fetches the newest readings from src and evaluates them. It is what the
// worker's job calls.
func (e *Engine) Run(ctx context.Context, src Source) error {
	since := e.cfg.Clock.Now().UTC().Add(-e.cfg.MaxSampleAge)
	samples, err := src.LatestSamplesSince(ctx, since)
	if err != nil {
		return err
	}
	res, err := e.Evaluate(ctx, samples)
	if res.Raised+res.Escalated+res.Deescalated+res.Cleared+res.Failures > 0 {
		e.cfg.Logger.InfoContext(ctx, "alert evaluation",
			"samples", res.Samples, "raised", res.Raised, "escalated", res.Escalated,
			"deescalated", res.Deescalated, "cleared", res.Cleared, "failures", res.Failures)
	}
	return err
}

// Job returns the job that evaluates the newest readings of src every
// interval.
func Job(e *Engine, src Source, every time.Duration) jobs.Job {
	return jobs.Job{
		Name:       "alerts",
		Every:      every,
		Timeout:    time.Minute,
		RunAtStart: true,
		Run:        func(ctx context.Context) error { return e.Run(ctx, src) },
	}
}
