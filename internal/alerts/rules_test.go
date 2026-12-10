package alerts

import (
	"math"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
	"github.com/zikriyonium/TGS/internal/telemetry"
)

func batteryRule() Rule {
	return Rule{
		Metric:    telemetry.MetricBatteryV,
		Direction: Below,
		Levels: []Level{
			{Severity: SeverityCritical, Limit: 3.4},
			{Severity: SeverityWarning, Limit: 3.6},
		},
		Hysteresis: 0.05,
	}
}

func heatRule() Rule {
	return Rule{
		Metric:    telemetry.MetricTemperatureC,
		Direction: Above,
		Levels: []Level{
			{Severity: SeverityCritical, Limit: 45},
			{Severity: SeverityWarning, Limit: 40},
		},
		Hysteresis: 1,
	}
}

func TestDefaultRulesAreValid(t *testing.T) {
	rules := DefaultRules()
	if len(rules) == 0 {
		t.Fatal("there must be default rules")
	}
	if err := ValidateRules(rules); err != nil {
		t.Fatalf("the default rules are not valid: %v", err)
	}
}

func TestEvaluateBelow(t *testing.T) {
	r := batteryRule()
	tests := []struct {
		name    string
		value   float64
		current Severity
		want    Severity
		limit   float64
	}{
		{"healthy", 3.9, "", "", 0},
		{"exactly at the warning limit", 3.6, "", "", 0},
		{"below the warning limit", 3.5, "", SeverityWarning, 3.6},
		{"below the critical limit", 3.3, "", SeverityCritical, 3.4},
		{"far below, straight from healthy", 2.0, "", SeverityCritical, 3.4},
		{"inside the band without an open alert", 3.62, "", "", 0},
		{"warning stays inside the band", 3.62, SeverityWarning, SeverityWarning, 3.6},
		{"warning clears beyond the band", 3.7, SeverityWarning, "", 0},
		{"critical stays inside the band", 3.42, SeverityCritical, SeverityCritical, 3.4},
		{"critical becomes warning once recovered", 3.5, SeverityCritical, SeverityWarning, 3.6},
		{"critical clears from far above", 4.0, SeverityCritical, "", 0},
		{"warning escalates", 3.3, SeverityWarning, SeverityCritical, 3.4},
	}
	for _, tt := range tests {
		level, active := r.Evaluate(tt.value, tt.current)
		if got := level.Severity; got != tt.want || active != (tt.want != "") || (active && level.Limit != tt.limit) {
			t.Errorf("%s: Evaluate(%v, %q) = %+v active=%v, want severity %q limit %v", tt.name, tt.value, tt.current, level, active, tt.want, tt.limit)
		}
	}
}

func TestEvaluateAbove(t *testing.T) {
	r := heatRule()
	tests := []struct {
		name    string
		value   float64
		current Severity
		want    Severity
	}{
		{"healthy", 30, "", ""},
		{"exactly at the warning limit", 40, "", ""},
		{"above the warning limit", 41, "", SeverityWarning},
		{"above the critical limit", 46, "", SeverityCritical},
		{"warning stays inside the band", 39.5, SeverityWarning, SeverityWarning},
		{"warning clears beyond the band", 38, SeverityWarning, ""},
		{"critical stays inside the band", 44.5, SeverityCritical, SeverityCritical},
		{"critical becomes warning once recovered", 43, SeverityCritical, SeverityWarning},
		{"critical clears from far below", 20, SeverityCritical, ""},
	}
	for _, tt := range tests {
		level, active := r.Evaluate(tt.value, tt.current)
		if level.Severity != tt.want || active != (tt.want != "") {
			t.Errorf("%s: Evaluate(%v, %q) = %+v active=%v, want %q", tt.name, tt.value, tt.current, level, active, tt.want)
		}
	}
}

func TestEvaluateWithASingleLevel(t *testing.T) {
	r := Rule{
		Metric:     telemetry.MetricSoilMoisturePct,
		Direction:  Below,
		Levels:     []Level{{Severity: SeverityWarning, Limit: 15}},
		Hysteresis: 2,
	}
	if _, active := r.Evaluate(20, ""); active {
		t.Error("20 % is fine")
	}
	if level, active := r.Evaluate(10, ""); !active || level.Limit != 15 {
		t.Errorf("10 %% is dry: %+v %v", level, active)
	}
	if _, active := r.Evaluate(16, SeverityWarning); !active {
		t.Error("16 % is inside the band of an open alert")
	}
	if _, active := r.Evaluate(17.5, SeverityWarning); active {
		t.Error("17.5 % is beyond the band")
	}
}

func TestRuleValidation(t *testing.T) {
	bad := map[string]func(r *Rule){
		"unknown metric":        func(r *Rule) { r.Metric = "wind_kmh" },
		"unknown direction":     func(r *Rule) { r.Direction = "sideways" },
		"no levels":             func(r *Rule) { r.Levels = nil },
		"four levels":           func(r *Rule) { r.Levels = append(r.Levels, r.Levels...) },
		"unknown severity":      func(r *Rule) { r.Levels[0].Severity = "fatal" },
		"same severity twice":   func(r *Rule) { r.Levels[1].Severity = SeverityCritical },
		"least serious first":   func(r *Rule) { r.Levels[0], r.Levels[1] = r.Levels[1], r.Levels[0] },
		"limits the wrong way":  func(r *Rule) { r.Levels[0].Limit, r.Levels[1].Limit = 3.6, 3.4 },
		"equal limits":          func(r *Rule) { r.Levels[1].Limit = r.Levels[0].Limit },
		"limit that is NaN":     func(r *Rule) { r.Levels[0].Limit = math.NaN() },
		"limit that is infinite": func(r *Rule) { r.Levels[0].Limit = math.Inf(-1) },
		"negative hysteresis":   func(r *Rule) { r.Hysteresis = -0.1 },
		"hysteresis NaN":        func(r *Rule) { r.Hysteresis = math.NaN() },
	}
	for name, mutate := range bad {
		r := batteryRule()
		r.Levels = append([]Level(nil), r.Levels...)
		mutate(&r)
		if err := r.Validate(); apperr.CodeOf(err) != "alert_rule_invalid" || apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("%s: err = %v, want invalid/alert_rule_invalid", name, err)
		}
	}

	above := heatRule()
	above.Levels = []Level{{Severity: SeverityCritical, Limit: 40}, {Severity: SeverityWarning, Limit: 45}}
	if err := above.Validate(); apperr.CodeOf(err) != "alert_rule_invalid" {
		t.Errorf("above with rising limits: %v", err)
	}

	if err := batteryRule().Validate(); err != nil {
		t.Errorf("a valid rule was rejected: %v", err)
	}
}

func TestValidateRulesRefusesDuplicates(t *testing.T) {
	if err := ValidateRules([]Rule{batteryRule(), batteryRule()}); apperr.CodeOf(err) != "alert_rule_invalid" {
		t.Errorf("the same metric and direction twice: %v", err)
	}
	other := batteryRule()
	other.Direction = Above
	other.Levels = []Level{{Severity: SeverityCritical, Limit: 4.3}, {Severity: SeverityWarning, Limit: 4.2}}
	if err := ValidateRules([]Rule{batteryRule(), other}); err != nil {
		t.Errorf("both directions of one metric are allowed: %v", err)
	}
	if err := ValidateRules(nil); err != nil {
		t.Errorf("no rules is valid: %v", err)
	}
}

func TestSeverityAndDirection(t *testing.T) {
	if !(SeverityCritical.Rank() > SeverityWarning.Rank() && SeverityWarning.Rank() > SeverityInfo.Rank() && SeverityInfo.Rank() > 0) {
		t.Error("severities must be ordered info < warning < critical")
	}
	if Severity("").Valid() || Severity("fatal").Valid() || !SeverityWarning.Valid() {
		t.Error("Severity.Valid() is wrong")
	}
	if Direction("").Valid() || !Below.Valid() || !Above.Valid() {
		t.Error("Direction.Valid() is wrong")
	}
}
