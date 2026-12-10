package alerts

import (
	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// Level is one step of a rule: the severity of the alert while the value is
// beyond Limit.
type Level struct {
	Severity Severity
	Limit    float64
}

// Rule says when a metric is a problem.
//
// Levels go from the most serious to the least serious. For direction Below
// the limits rise along the list (critical below 3.4, warning below 3.6), for
// Above they fall (critical above 45, warning above 40).
//
// Hysteresis stops an alert from switching on and off while the value hovers
// around a limit: an open alert only gives up a level when the value is
// Hysteresis beyond that level's limit on the safe side.
type Rule struct {
	Metric     telemetry.Metric
	Direction  Direction
	Levels     []Level
	Hysteresis float64
}

// Validate reports whether the rule is well formed.
func (r Rule) Validate() error {
	known := false
	for _, m := range telemetry.AllMetrics() {
		if m == r.Metric {
			known = true
		}
	}
	if !known {
		return invalidRule("the metric is not known")
	}
	if !r.Direction.Valid() {
		return invalidRule("the direction must be below or above")
	}
	if len(r.Levels) == 0 || len(r.Levels) > 3 {
		return invalidRule("a rule needs 1 to 3 levels")
	}
	if !finite(r.Hysteresis) || r.Hysteresis < 0 {
		return invalidRule("the hysteresis must be a number that is not negative")
	}

	for i, l := range r.Levels {
		if !l.Severity.Valid() || !finite(l.Limit) {
			return invalidRule("every level needs a known severity and a finite limit")
		}
		if i == 0 {
			continue
		}
		prev := r.Levels[i-1]
		if l.Severity.Rank() >= prev.Severity.Rank() {
			return invalidRule("levels must go from the most to the least serious")
		}
		if r.Direction == Below && l.Limit <= prev.Limit {
			return invalidRule("for below, a less serious level needs a higher limit")
		}
		if r.Direction == Above && l.Limit >= prev.Limit {
			return invalidRule("for above, a less serious level needs a lower limit")
		}
	}
	return nil
}

func invalidRule(msg string) error {
	return apperr.New(apperr.KindInvalid, "alert_rule_invalid", msg)
}

func (r Rule) violates(l Level, v float64) bool {
	if r.Direction == Below {
		return v < l.Limit
	}
	return v > l.Limit
}

func (r Rule) recovered(l Level, v float64) bool {
	if r.Direction == Below {
		return v >= l.Limit+r.Hysteresis
	}
	return v <= l.Limit-r.Hysteresis
}

// Evaluate returns the level that applies to value, if any. current is the
// severity of the alert that is open now (empty when there is none): a level
// that is part of the open alert stays active until the value has recovered
// beyond its hysteresis.
func (r Rule) Evaluate(value float64, current Severity) (Level, bool) {
	for _, l := range r.Levels {
		if r.violates(l, value) {
			return l, true
		}
		if current.Rank() >= l.Severity.Rank() && !r.recovered(l, value) {
			return l, true
		}
	}
	return Level{}, false
}

// ValidateRules checks every rule and that no metric and direction appears
// twice.
func ValidateRules(rules []Rule) error {
	type key struct {
		metric    telemetry.Metric
		direction Direction
	}
	seen := make(map[key]bool, len(rules))
	for _, r := range rules {
		if err := r.Validate(); err != nil {
			return err
		}
		k := key{metric: r.Metric, direction: r.Direction}
		if seen[k] {
			return invalidRule("a metric can have only one rule per direction")
		}
		seen[k] = true
	}
	return nil
}

// DefaultRules returns the rules used until stations can have their own. All
// limits are PROPOSED and wait for the owner's approval.
func DefaultRules() []Rule {
	return []Rule{
		{
			Metric:    telemetry.MetricTemperatureC,
			Direction: Below,
			Levels: []Level{
				{Severity: SeverityCritical, Limit: 0},
				{Severity: SeverityWarning, Limit: 4},
			},
			Hysteresis: 1,
		},
		{
			Metric:    telemetry.MetricTemperatureC,
			Direction: Above,
			Levels: []Level{
				{Severity: SeverityCritical, Limit: 45},
				{Severity: SeverityWarning, Limit: 40},
			},
			Hysteresis: 1,
		},
		{
			Metric:    telemetry.MetricBatteryV,
			Direction: Below,
			Levels: []Level{
				{Severity: SeverityCritical, Limit: 3.4},
				{Severity: SeverityWarning, Limit: 3.6},
			},
			Hysteresis: 0.05,
		},
		{
			Metric:    telemetry.MetricSoilMoisturePct,
			Direction: Below,
			Levels: []Level{
				{Severity: SeverityWarning, Limit: 15},
			},
			Hysteresis: 2,
		},
	}
}
