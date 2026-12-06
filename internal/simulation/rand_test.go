package simulation

import (
	"reflect"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/telemetry"
)

func TestRandIsDeterministic(t *testing.T) {
	a, b, c := NewRand(1), NewRand(1), NewRand(2)
	differs := false
	for i := 0; i < 10; i++ {
		x, y, z := a.Uint64(), b.Uint64(), c.Uint64()
		if x != y {
			t.Fatalf("the same seed gave different values at step %d", i)
		}
		if x != z {
			differs = true
		}
	}
	if !differs {
		t.Fatal("different seeds must give different sequences")
	}
}

func TestRandRanges(t *testing.T) {
	r := NewRand(5)
	for i := 0; i < 1000; i++ {
		if f := r.Float64(); f < 0 || f >= 1 {
			t.Fatalf("Float64() = %v, want [0, 1)", f)
		}
		if d := r.Duration(10 * time.Second); d < 0 || d >= 10*time.Second {
			t.Fatalf("Duration() = %v, want [0, 10s)", d)
		}
		if r.Chance(0) {
			t.Fatal("Chance(0) must be false")
		}
		if !r.Chance(1) {
			t.Fatal("Chance(1) must be true")
		}
	}
	if r.Duration(0) != 0 || r.Duration(-time.Second) != 0 {
		t.Fatal("a non-positive limit must give a zero duration")
	}
}

func TestEnvironmentValuesArePlausible(t *testing.T) {
	env := NewEnvironment(42, DefaultEnv())
	for i := 0; i < 432; i++ {
		ts := testStart.Add(time.Duration(i) * 10 * time.Minute)
		values := env.At(ts, time.Minute)
		if len(values) != 7 {
			t.Fatalf("expected 7 metrics, got %d", len(values))
		}
		for m, v := range values {
			if err := telemetry.ValidateValue(m, v); err != nil {
				t.Fatalf("%s at %v = %v: %v", m, ts, v, err)
			}
		}
		if values[telemetry.MetricDewPointC] > values[telemetry.MetricTemperatureC] {
			t.Fatalf("dew point above temperature at %v: %v", ts, values)
		}
	}
}

func TestEnvironmentIsAPureFunctionOfTime(t *testing.T) {
	env := NewEnvironment(9, DefaultEnv())
	ts := testStart.Add(37 * time.Minute)

	first := env.At(ts, time.Minute)
	env.At(testStart.Add(5*time.Hour), time.Minute)
	second := env.At(ts, time.Minute)

	if !reflect.DeepEqual(first, second) {
		t.Fatalf("the same instant gave different values: %v vs %v", first, second)
	}
	other := NewEnvironment(10, DefaultEnv()).At(ts, time.Minute)
	if reflect.DeepEqual(first, other) {
		t.Fatal("a different seed must give different noise")
	}
}

func TestEnvironmentFollowsTheDay(t *testing.T) {
	env := NewEnvironment(1, DefaultEnv())
	hot := env.At(time.Date(2026, 12, 3, 8, 30, 0, 0, time.UTC), time.Minute)   // 14:00 IST
	cold := env.At(time.Date(2026, 12, 2, 22, 30, 0, 0, time.UTC), time.Minute) // 04:00 IST

	if diff := hot[telemetry.MetricTemperatureC] - cold[telemetry.MetricTemperatureC]; diff <= 8 {
		t.Fatalf("afternoon should be much warmer than the early morning, difference was %v", diff)
	}
}

func TestEnvironmentRain(t *testing.T) {
	always := DefaultEnv()
	always.RainChance = 1
	never := DefaultEnv()
	never.RainChance = 0

	for i := 0; i < 10; i++ {
		ts := testStart.Add(time.Duration(i) * time.Hour)
		if v := NewEnvironment(1, always).At(ts, time.Minute)[telemetry.MetricRainMM]; v <= 0 {
			t.Fatalf("with RainChance 1 it must rain, got %v at %v", v, ts)
		}
		if v := NewEnvironment(1, never).At(ts, time.Minute)[telemetry.MetricRainMM]; v != 0 {
			t.Fatalf("with RainChance 0 it must not rain, got %v at %v", v, ts)
		}
	}
}

func TestEnvironmentBatteryOffset(t *testing.T) {
	weak := DefaultEnv()
	weak.BatteryOffsetV = -0.4

	normal := NewEnvironment(5, DefaultEnv()).At(testStart, time.Minute)[telemetry.MetricBatteryV]
	low := NewEnvironment(5, weak).At(testStart, time.Minute)[telemetry.MetricBatteryV]

	if diff := normal - low; diff < 0.38 || diff > 0.42 {
		t.Fatalf("battery offset of -0.4 V gave a difference of %v", diff)
	}
}

func TestDewPoint(t *testing.T) {
	if got := dewPointC(25, 100); got < 24.95 || got > 25.05 {
		t.Errorf("dew point at 100%% humidity = %v, want about 25", got)
	}
	if got := dewPointC(25, 50); got < 13.5 || got > 14.2 {
		t.Errorf("dew point at 25 C and 50%% = %v, want about 13.9", got)
	}
}
