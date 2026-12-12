package alerts

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
	"github.com/zikriyonium/TGS/internal/stations"
)

func fp(v float64) *float64 { return &v }

func ov(metric telemetry.Metric, dir Direction) Override {
	return Override{Metric: metric, Direction: dir, UpdatedAt: engNow, UpdatedBy: "admin-1"}
}

func levelsOf(r Rule) map[Severity]float64 {
	out := make(map[Severity]float64)
	for _, l := range r.Levels {
		out[l.Severity] = l.Limit
	}
	return out
}

func TestOverrideValidation(t *testing.T) {
	good := ov(telemetry.MetricTemperatureC, Above)
	good.Warning = fp(35)
	if err := good.Validate(); err != nil {
		t.Fatalf("a valid override was rejected: %v", err)
	}

	valid := map[string]func(o *Override){
		"disabled only":         func(o *Override) { o.Warning = nil; o.Disabled = true },
		"hysteresis only":       func(o *Override) { o.Warning = nil; o.Hysteresis = fp(2) },
		"both limits in order":  func(o *Override) { o.Critical = fp(50); o.Warning = fp(35) },
		"zero hysteresis":       func(o *Override) { o.Hysteresis = fp(0) },
		"a negative limit":      func(o *Override) { o.Direction = Below; o.Warning = fp(-5) },
		"disabled with a limit": func(o *Override) { o.Disabled = true },
	}
	for name, mutate := range valid {
		o := good
		mutate(&o)
		if err := o.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	invalid := map[string]func(o *Override){
		"unknown metric":      func(o *Override) { o.Metric = "wind_kmh" },
		"unknown direction":   func(o *Override) { o.Direction = "sideways" },
		"nobody":              func(o *Override) { o.UpdatedBy = "" },
		"no time":             func(o *Override) { o.UpdatedAt = time.Time{} },
		"NaN limit":           func(o *Override) { o.Warning = fp(math.NaN()) },
		"huge limit":          func(o *Override) { o.Warning = fp(1e10) },
		"negative hysteresis": func(o *Override) { o.Hysteresis = fp(-1) },
		"nothing set":         func(o *Override) { o.Warning = nil },
		"below, wrong order":  func(o *Override) { o.Direction = Below; o.Critical = fp(4); o.Warning = fp(0) },
		"above, wrong order":  func(o *Override) { o.Critical = fp(40); o.Warning = fp(45) },
	}
	for name, mutate := range invalid {
		o := good
		mutate(&o)
		if err := o.Validate(); apperr.CodeOf(err) != "alert_rule_invalid" || apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid/alert_rule_invalid", name, err)
		}
	}
}

func TestOverrideRuleKeepsWhatIsNotGiven(t *testing.T) {
	base := heatRule() // critical above 45, warning above 40, hysteresis 1

	o := ov(telemetry.MetricTemperatureC, Above)
	o.Warning = fp(35)
	r, err := o.Rule(&base)
	if err != nil {
		t.Fatal(err)
	}
	if got := levelsOf(r); got[SeverityCritical] != 45 || got[SeverityWarning] != 35 || r.Hysteresis != 1 || len(r.Levels) != 2 || r.Levels[0].Severity != SeverityCritical {
		t.Fatalf("rule = %+v; only the warning limit changes", r)
	}

	o = ov(telemetry.MetricTemperatureC, Above)
	o.Critical = fp(50)
	if r, err := o.Rule(&base); err != nil || levelsOf(r)[SeverityCritical] != 50 || levelsOf(r)[SeverityWarning] != 40 {
		t.Fatalf("rule = %+v, %v", r, err)
	}

	o = ov(telemetry.MetricTemperatureC, Above)
	o.Hysteresis = fp(3)
	if r, err := o.Rule(&base); err != nil || r.Hysteresis != 3 || levelsOf(r)[SeverityWarning] != 40 {
		t.Fatalf("rule = %+v, %v", r, err)
	}

	o = ov(telemetry.MetricTemperatureC, Above)
	o.Warning = fp(46)
	if _, err := o.Rule(&base); apperr.CodeOf(err) != "alert_rule_invalid" {
		t.Fatalf("a warning limit above the default critical limit must be refused: %v", err)
	}

	fresh := ov(telemetry.MetricHumidityPct, Below)
	fresh.Warning = fp(30)
	if r, err := fresh.Rule(nil); err != nil || len(r.Levels) != 1 || r.Levels[0].Limit != 30 || r.Hysteresis != 0 {
		t.Fatalf("a new rule = %+v, %v", r, err)
	}
	onlyHysteresis := ov(telemetry.MetricHumidityPct, Below)
	onlyHysteresis.Hysteresis = fp(2)
	if _, err := onlyHysteresis.Rule(nil); apperr.CodeOf(err) != "alert_rule_invalid" {
		t.Fatalf("a new rule without a limit must be refused: %v", err)
	}

	off := ov(telemetry.MetricTemperatureC, Above)
	off.Disabled = true
	if _, err := off.Rule(&base); err == nil {
		t.Fatal("a disabled override has no rule")
	}
}

func TestMerge(t *testing.T) {
	base := DefaultRules()

	heat := ov(telemetry.MetricTemperatureC, Above)
	heat.Warning = fp(35)
	battery := ov(telemetry.MetricBatteryV, Below)
	battery.Disabled = true
	humidity := ov(telemetry.MetricHumidityPct, Below)
	humidity.Warning = fp(30)
	broken := ov(telemetry.MetricSoilMoisturePct, Below)
	broken.Critical, broken.Warning = fp(20), fp(10)
	unknown := ov("wind_kmh", Below)
	unknown.Warning = fp(1)

	rules, skipped := Merge(base, []Override{heat, battery, humidity, broken, unknown})
	if len(skipped) != 2 {
		t.Fatalf("skipped = %v, want the broken and the unknown override", skipped)
	}

	find := func(metric telemetry.Metric, dir Direction) (Rule, bool) {
		for _, r := range rules {
			if r.Metric == metric && r.Direction == dir {
				return r, true
			}
		}
		return Rule{}, false
	}
	if r, ok := find(telemetry.MetricTemperatureC, Above); !ok || levelsOf(r)[SeverityWarning] != 35 || levelsOf(r)[SeverityCritical] != 45 {
		t.Errorf("heat rule = %+v", r)
	}
	if _, ok := find(telemetry.MetricBatteryV, Below); ok {
		t.Error("the battery rule must be gone")
	}
	if r, ok := find(telemetry.MetricHumidityPct, Below); !ok || levelsOf(r)[SeverityWarning] != 30 {
		t.Errorf("humidity rule = %+v", r)
	}
	if r, ok := find(telemetry.MetricSoilMoisturePct, Below); !ok || levelsOf(r)[SeverityWarning] != 15 {
		t.Errorf("a broken override must leave the default in place: %+v", r)
	}
	if r, ok := find(telemetry.MetricTemperatureC, Below); !ok || levelsOf(r)[SeverityCritical] != 0 {
		t.Errorf("the frost rule must be untouched: %+v", r)
	}

	if got := levelsOf(base[1]); got[SeverityWarning] != 40 || len(base) != 4 {
		t.Fatalf("Merge must not change the default rules: %+v (%d rules)", base[1], len(base))
	}
	if err := ValidateRules(rules); err != nil {
		t.Fatalf("the merged rules must be valid: %v", err)
	}

	if rules, skipped := Merge(base, nil); len(skipped) != 0 || len(rules) != len(base) {
		t.Fatalf("no overrides leave the defaults: %d rules, skipped %v", len(rules), skipped)
	}
}

func TestMemoryOverrides(t *testing.T) {
	m, st := NewMemoryOverrides(), newStationID(t)

	if got, err := m.Overrides(bg, st); err != nil || len(got) != 0 {
		t.Fatalf("Overrides() of nothing = %v, %v", got, err)
	}

	temp := ov(telemetry.MetricTemperatureC, Above)
	temp.Warning = fp(35)
	bat := ov(telemetry.MetricBatteryV, Below)
	bat.Warning = fp(3.7)
	for _, o := range []Override{temp, bat} {
		if err := m.PutOverride(bg, st, o); err != nil {
			t.Fatal(err)
		}
	}
	bat.Warning = fp(3.8)
	if err := m.PutOverride(bg, st, bat); err != nil {
		t.Fatal(err)
	}

	got, err := m.Overrides(bg, st)
	if err != nil || len(got) != 2 || got[0].Metric != telemetry.MetricBatteryV || got[1].Metric != telemetry.MetricTemperatureC {
		t.Fatalf("Overrides() = %+v, %v; want them ordered by metric", got, err)
	}
	if *got[0].Warning != 3.8 {
		t.Fatalf("an override must replace the one of the same metric and direction: %v", *got[0].Warning)
	}

	*got[0].Warning = 99
	if again, _ := m.Overrides(bg, st); *again[0].Warning != 3.8 {
		t.Fatal("changing a result must not change the store")
	}

	other := newStationID(t)
	if got, _ := m.Overrides(bg, other); len(got) != 0 {
		t.Fatalf("another station has none: %+v", got)
	}

	if err := m.DeleteOverride(bg, st, telemetry.MetricBatteryV, Below); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteOverride(bg, st, telemetry.MetricBatteryV, Below); err != nil {
		t.Fatalf("deleting twice must not fail: %v", err)
	}
	if got, _ := m.Overrides(bg, st); len(got) != 1 {
		t.Fatalf("Overrides() after a delete = %+v", got)
	}

	bad := ov(telemetry.MetricBatteryV, Below)
	if err := m.PutOverride(bg, st, bad); apperr.CodeOf(err) != "alert_rule_invalid" {
		t.Fatalf("an override that sets nothing: %v", err)
	}
	if m.Calls() != 5 {
		t.Fatalf("Calls() = %d, want 5", m.Calls())
	}
}

// newOverrideEngine gives the fixture an engine that uses the overrides in mem.
func newOverrideEngine(t *testing.T, f *fixture, mem *MemoryOverrides) {
	t.Helper()
	eng, err := NewEngine(Config{Store: f.store, Stations: f.repo, Clock: f.clk, Overrides: mem})
	if err != nil {
		t.Fatal(err)
	}
	f.eng = eng
}

func TestAStationCanHaveItsOwnLimit(t *testing.T) {
	f := newFixture(t, nil)
	heat := func(seq uint64) telemetry.Sample {
		return f.sample(seq, map[telemetry.Metric]float64{telemetry.MetricTemperatureC: 36})
	}

	if res := f.eval(t, heat(1)); res.Raised != 0 {
		t.Fatalf("36 degrees is fine with the default limit: %+v", res)
	}

	mem := NewMemoryOverrides()
	o := ov(telemetry.MetricTemperatureC, Above)
	o.Warning = fp(35)
	if err := mem.PutOverride(bg, f.st, o); err != nil {
		t.Fatal(err)
	}
	newOverrideEngine(t, f, mem)

	if res := f.eval(t, heat(2)); res != (Result{Samples: 1, Raised: 1}) {
		t.Fatalf("36 degrees is a warning at this station: %+v", res)
	}
	if a := f.open(t, telemetry.MetricTemperatureC, Above); a.Severity != SeverityWarning || a.Limit != 35 {
		t.Fatalf("alert = %+v, want a warning with the station's limit 35", a)
	}
}

func TestDisablingARuleClearsItsOpenAlert(t *testing.T) {
	f := newFixture(t, nil)
	mem := NewMemoryOverrides()
	newOverrideEngine(t, f, mem)

	if res := f.eval(t, f.sample(1, battery(3.5))); res != (Result{Samples: 1, Raised: 1}) {
		t.Fatalf("first reading: %+v", res)
	}

	off := ov(telemetry.MetricBatteryV, Below)
	off.Disabled = true
	if err := mem.PutOverride(bg, f.st, off); err != nil {
		t.Fatal(err)
	}
	if res := f.eval(t, f.sample(2, battery(3.5))); res != (Result{Samples: 1}) {
		t.Fatalf("a change takes effect only after the rules were read again: %+v", res)
	}

	f.clk.Advance(DefaultOverrideTTL + time.Second)
	if res := f.eval(t, f.sample(3, battery(3.5))); res != (Result{Samples: 1, Cleared: 1}) {
		t.Fatalf("after the rules were read again the alert must clear: %+v", res)
	}
	if _, found, _ := f.store.FindOpen(bg, f.st, telemetry.MetricBatteryV, Below); found {
		t.Fatal("no battery alert may stay open when its rule is switched off")
	}

	f.clk.Advance(time.Second)
	if res := f.eval(t, f.sample(4, battery(3.0))); res.Raised != 0 {
		t.Fatalf("a switched-off rule must not raise: %+v", res)
	}
}

func TestStationRulesAreCached(t *testing.T) {
	f := newFixture(t, nil)
	mem := NewMemoryOverrides()
	newOverrideEngine(t, f, mem)

	for seq := uint64(1); seq <= 3; seq++ {
		f.eval(t, f.sample(seq, battery(3.9)))
	}
	if mem.Calls() != 1 {
		t.Fatalf("overrides were read %d times, want 1 within the cache time", mem.Calls())
	}

	f.clk.Advance(DefaultOverrideTTL + time.Second)
	f.eval(t, f.sample(4, battery(3.9)))
	if mem.Calls() != 2 {
		t.Fatalf("overrides were read %d times, want 2 after the cache time", mem.Calls())
	}
}

func TestAnInvalidOverrideRowIsIgnored(t *testing.T) {
	f := newFixture(t, nil)
	mem := NewMemoryOverrides()
	broken := ov(telemetry.MetricBatteryV, Below)
	broken.Critical, broken.Warning = fp(3.9), fp(3.6) // the critical limit above the warning limit
	mem.force(f.st, broken)
	newOverrideEngine(t, f, mem)

	res, err := f.eng.Evaluate(bg, []telemetry.Sample{f.sample(1, battery(3.5))})
	if err != nil || res != (Result{Samples: 1, Raised: 1}) {
		t.Fatalf("Evaluate() = %+v, %v; the default rule must still apply", res, err)
	}
	if a := f.open(t, telemetry.MetricBatteryV, Below); a.Limit != 3.6 {
		t.Fatalf("alert = %+v, want the default limit 3.6", a)
	}
}

type failingOverrides struct{}

func (failingOverrides) Overrides(context.Context, stations.StationID) ([]Override, error) {
	return nil, apperr.New(apperr.KindUnavailable, "db_down", "database unavailable")
}

func TestAnOverrideSourceFailureIsReported(t *testing.T) {
	f := newFixture(t, nil)
	eng, err := NewEngine(Config{Store: f.store, Stations: f.repo, Clock: f.clk, Overrides: failingOverrides{}})
	if err != nil {
		t.Fatal(err)
	}

	res, err := eng.Evaluate(bg, []telemetry.Sample{f.sample(1, battery(3.5))})
	if apperr.CodeOf(err) != "alerts_incomplete" || res.Failures != 1 || res.Raised != 0 {
		t.Fatalf("Evaluate() = %+v, %v; want one failure and no alert", res, err)
	}
	if got := len(f.all(t)); got != 0 {
		t.Fatalf("alerts = %d, want none", got)
	}
}

func TestNewEngineRejectsANegativeRuleCacheTime(t *testing.T) {
	f := newFixture(t, nil)
	if _, err := NewEngine(Config{Store: f.store, Stations: f.repo, OverrideTTL: -time.Second}); apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("err = %v, want invalid", err)
	}
}
