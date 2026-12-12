package alerts

import (
	"context"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/stations"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

// maxOverrideValue bounds the limits and the hysteresis a station may set.
const maxOverrideValue = 1e9

// Override is a station's change to one default rule.
//
// A limit that is nil keeps the default's limit, and so does the hysteresis.
// So an override that only gives Warning moves the warning limit and leaves
// the critical limit and the hysteresis as they are. With Disabled the rule
// does not apply to the station at all. An override for a metric and
// direction that have no default creates a new rule, which then needs at least
// one limit.
type Override struct {
	Metric     telemetry.Metric
	Direction  Direction
	Disabled   bool
	Critical   *float64
	Warning    *float64
	Hysteresis *float64
	UpdatedAt  time.Time
	UpdatedBy  string
}

// KnownMetric reports whether m is a metric the platform knows.
func KnownMetric(m telemetry.Metric) bool {
	for _, known := range telemetry.AllMetrics() {
		if known == m {
			return true
		}
	}
	return false
}

func badNumber(v *float64, allowNegative bool) bool {
	if v == nil {
		return false
	}
	if !finite(*v) || math.Abs(*v) > maxOverrideValue {
		return true
	}
	return !allowNegative && *v < 0
}

// Validate reports whether the override can be stored. It checks what the
// override says by itself; whether the result fits the default rule is checked
// by Rule.
func (o Override) Validate() error {
	switch {
	case !KnownMetric(o.Metric):
		return invalidRule("the metric is not known")
	case !o.Direction.Valid():
		return invalidRule("the direction must be below or above")
	case o.UpdatedBy == "" || len(o.UpdatedBy) > 255:
		return invalidRule("the person making the change must be identified")
	case o.UpdatedAt.IsZero():
		return invalidRule("the change needs a time")
	case badNumber(o.Critical, true) || badNumber(o.Warning, true):
		return invalidRule("a limit must be a finite number of reasonable size")
	case badNumber(o.Hysteresis, false):
		return invalidRule("the hysteresis must be a finite number that is not negative")
	case !o.Disabled && o.Critical == nil && o.Warning == nil && o.Hysteresis == nil:
		return invalidRule("give a limit or the hysteresis, or disable the rule")
	}

	if o.Critical != nil && o.Warning != nil {
		if o.Direction == Below && *o.Critical >= *o.Warning {
			return invalidRule("for below, the critical limit must be lower than the warning limit")
		}
		if o.Direction == Above && *o.Critical <= *o.Warning {
			return invalidRule("for above, the critical limit must be higher than the warning limit")
		}
	}
	return nil
}

// Rule returns the rule the station gets: the default rule base (nil when
// there is none) with what the override gives put over it. The result is
// validated, so a warning limit that conflicts with the default critical limit
// is refused.
func (o Override) Rule(base *Rule) (Rule, error) {
	if err := o.Validate(); err != nil {
		return Rule{}, err
	}
	if o.Disabled {
		return Rule{}, invalidRule("a disabled rule has no limits")
	}

	critical, warning := o.Critical, o.Warning
	hysteresis := 0.0
	if base != nil {
		hysteresis = base.Hysteresis
		for _, l := range base.Levels {
			limit := l.Limit
			switch l.Severity {
			case SeverityCritical:
				if critical == nil {
					critical = &limit
				}
			case SeverityWarning:
				if warning == nil {
					warning = &limit
				}
			}
		}
	}
	if o.Hysteresis != nil {
		hysteresis = *o.Hysteresis
	}

	var levels []Level
	if critical != nil {
		levels = append(levels, Level{Severity: SeverityCritical, Limit: *critical})
	}
	if warning != nil {
		levels = append(levels, Level{Severity: SeverityWarning, Limit: *warning})
	}

	rule := Rule{Metric: o.Metric, Direction: o.Direction, Levels: levels, Hysteresis: hysteresis}
	if err := rule.Validate(); err != nil {
		return Rule{}, err
	}
	return rule, nil
}

// Merge puts a station's overrides over the default rules. It never changes
// base. An override that cannot be applied (its metric is unknown, or the
// result is not a valid rule) is left out and reported in skipped, so one bad
// row never stops the station's other rules.
func Merge(base []Rule, overrides []Override) (rules []Rule, skipped []error) {
	rules = slices.Clone(base)
	for _, o := range overrides {
		if !KnownMetric(o.Metric) || !o.Direction.Valid() {
			skipped = append(skipped, invalidRule("an override names an unknown metric or direction"))
			continue
		}

		idx := slices.IndexFunc(rules, func(r Rule) bool { return r.Metric == o.Metric && r.Direction == o.Direction })
		if o.Disabled {
			if idx >= 0 {
				rules = slices.Delete(rules, idx, idx+1)
			}
			continue
		}

		var basePtr *Rule
		if idx >= 0 {
			b := rules[idx]
			basePtr = &b
		}
		rule, err := o.Rule(basePtr)
		if err != nil {
			skipped = append(skipped, err)
			continue
		}
		if idx >= 0 {
			rules[idx] = rule
		} else {
			rules = append(rules, rule)
		}
	}
	return rules, skipped
}

// OverrideSource gives the engine the overrides of a station.
type OverrideSource interface {
	Overrides(ctx context.Context, station stations.StationID) ([]Override, error)
}

// OverrideStore keeps the overrides of stations.
//
// PutOverride replaces the override of the same metric and direction; it
// refuses an invalid override with KindInvalid and code alert_rule_invalid and
// an unknown station with KindNotFound and code station_not_found.
// DeleteOverride succeeds when there is nothing to delete.
type OverrideStore interface {
	OverrideSource
	PutOverride(ctx context.Context, station stations.StationID, o Override) error
	DeleteOverride(ctx context.Context, station stations.StationID, metric telemetry.Metric, direction Direction) error
}

func cloneFloat(v *float64) *float64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

func cloneOverride(o Override) Override {
	o.Critical, o.Warning, o.Hysteresis = cloneFloat(o.Critical), cloneFloat(o.Warning), cloneFloat(o.Hysteresis)
	return o
}

// MemoryOverrides is an in-memory OverrideStore for tests and local
// development.
type MemoryOverrides struct {
	mu    sync.Mutex
	rows  map[stations.StationID][]Override
	calls int
}

var _ OverrideStore = (*MemoryOverrides)(nil)

// NewMemoryOverrides creates an empty MemoryOverrides.
func NewMemoryOverrides() *MemoryOverrides {
	return &MemoryOverrides{rows: make(map[stations.StationID][]Override)}
}

// Calls returns how often Overrides was called.
func (m *MemoryOverrides) Calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

// force stores an override without validating it, to test how the engine
// copes with a row the database should never hold.
func (m *MemoryOverrides) force(station stations.StationID, o Override) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[station] = append(m.rows[station], cloneOverride(o))
}

// Overrides implements OverrideSource. The result is ordered by metric and
// direction.
func (m *MemoryOverrides) Overrides(ctx context.Context, station stations.StationID) ([]Override, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++

	out := make([]Override, 0, len(m.rows[station]))
	for _, o := range m.rows[station] {
		out = append(out, cloneOverride(o))
	}
	slices.SortFunc(out, func(a, b Override) int {
		if c := strings.Compare(string(a.Metric), string(b.Metric)); c != 0 {
			return c
		}
		return strings.Compare(string(a.Direction), string(b.Direction))
	})
	return out, nil
}

// PutOverride implements OverrideStore.
func (m *MemoryOverrides) PutOverride(ctx context.Context, station stations.StationID, o Override) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := o.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	rows := m.rows[station]
	for i := range rows {
		if rows[i].Metric == o.Metric && rows[i].Direction == o.Direction {
			rows[i] = cloneOverride(o)
			return nil
		}
	}
	m.rows[station] = append(rows, cloneOverride(o))
	return nil
}

// DeleteOverride implements OverrideStore.
func (m *MemoryOverrides) DeleteOverride(ctx context.Context, station stations.StationID, metric telemetry.Metric, direction Direction) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[station] = slices.DeleteFunc(m.rows[station], func(o Override) bool {
		return o.Metric == metric && o.Direction == direction
	})
	return nil
}

var _ = apperr.KindInvalid
